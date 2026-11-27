package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type predicateExpressionRule struct{}

func (predicateExpressionRule) Name() string { return "PG.PREDICATE_EXPRESSION" }
func (predicateExpressionRule) SubRules() []string {
	return []string{"PG.PREDICATE_EXPRESSION.REVIEW_ACCESS_PATH"}
}
func (predicateExpressionRule) Requirements() Requirement { return RequiresAST }
func (predicateExpressionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	clauses := ctx.Statement.PredicateClauses()
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionPredicateExpression {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issue := describe(&analysis.Issue{
			Rule: "PG.PREDICATE_EXPRESSION", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "PREDICATE_EXPRESSION", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Targets: predicateOperandTargets(ctx.Statement, clauses, condition),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.PREDICATE_EXPRESSION.REVIEW_ACCESS_PATH", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
				predicateExpressionSummaryMessage, nil, predicateExpressionReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, predicateExpressionDescriptionMessage, nil)
		enrichPredicateIndexIssue(ctx, condition, issue)
		issues = append(issues, issue)
	}
	return issues
}

func (predicateExpressionRule) EnrichStatic(ctx *AnalyzeContext, issues []*analysis.Issue) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) {
		return issues
	}
	result := append([]*analysis.Issue(nil), issues...)
	for i, issue := range issues {
		if issue == nil || issue.Location == nil {
			continue
		}
		for _, fact := range ctx.Statement.Conditions {
			if fact.Kind == parser.ConditionPredicateExpression && fact.Location.StartOffset == issue.Location.StartOffset && fact.Location.EndOffset == issue.Location.EndOffset {
				copy := *issue
				enrichPredicateIndexIssue(ctx, fact, &copy)
				result[i] = &copy
				break
			}
		}
	}
	return result
}

type orDifferentRelationsRule struct{}

func (orDifferentRelationsRule) Name() string { return "PG.OR_DIFFERENT_RELATIONS" }
func (orDifferentRelationsRule) SubRules() []string {
	return []string{"PG.OR_DIFFERENT_RELATIONS.REVIEW_PLAN"}
}
func (orDifferentRelationsRule) Requirements() Requirement { return RequiresAST }
func (orDifferentRelationsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionORDifferentRelations {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, condition.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.OR_DIFFERENT_RELATIONS", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "OR_DIFFERENT_RELATIONS", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Location: analysisLocation(condition.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.OR_DIFFERENT_RELATIONS.REVIEW_PLAN", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				orDifferentRelationsSummaryMessage, nil, orDifferentRelationsReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, orDifferentRelationsDescriptionMessage, map[string]any{
				"Relations": strings.Join(condition.Relations, ", "),
			}))
	}
	return issues
}

type duplicateRelationAliasRule struct{}

func (duplicateRelationAliasRule) Name() string { return "PG.DUPLICATE_RELATION_ALIAS" }
func (duplicateRelationAliasRule) SubRules() []string {
	return []string{"PG.DUPLICATE_RELATION_ALIAS.USE_UNIQUE_ALIAS"}
}
func (duplicateRelationAliasRule) Requirements() Requirement { return RequiresAST }
func (duplicateRelationAliasRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	byBlock := relationsByQueryBlock(ctx.Statement.Relations)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range sortedRelationBlockIDs(byBlock) {
		seen := make(map[string]struct{})
		for _, relation := range byBlock[blockID] {
			alias := relation.Alias.Value
			if alias == "" {
				continue
			}
			if _, duplicate := seen[alias]; !duplicate {
				seen[alias] = struct{}{}
				continue
			}
			issues = append(issues, describe(&analysis.Issue{
				Rule: "PG.DUPLICATE_RELATION_ALIAS", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
				Type: "DUPLICATE_RELATION_ALIAS", Severity: analysis.SeverityCritical, Clause: "FROM",
				Schema: relation.Schema.Value, Table: relation.Name.Value, Location: analysisLocation(relation.Location),

				Suggestions: []*analysis.Suggestion{localizedSuggestion(
					"PG.DUPLICATE_RELATION_ALIAS.USE_UNIQUE_ALIAS", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
					duplicateRelationAliasSummaryMessage, nil, duplicateRelationAliasReasonMessage, nil,
				)},
			},
				ctx.Catalog, ctx.Language, duplicateRelationAliasDescriptionMessage, map[string]any{"Alias": alias}))
		}
	}
	return issues
}

type redundantRelationAliasRule struct{}

func (redundantRelationAliasRule) Name() string { return "PG.REDUNDANT_RELATION_ALIAS" }
func (redundantRelationAliasRule) SubRules() []string {
	return []string{"PG.REDUNDANT_RELATION_ALIAS.REMOVE_REDUNDANCY"}
}
func (redundantRelationAliasRule) Requirements() Requirement { return RequiresAST }
func (redundantRelationAliasRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, relation := range ctx.Statement.Relations {
		if relation.Alias.Value == "" || relation.Alias.Value != relation.Name.Value {
			continue
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.REDUNDANT_RELATION_ALIAS", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
			Type: "REDUNDANT_RELATION_ALIAS", Severity: analysis.SeverityNotice, Clause: "FROM",
			Schema: relation.Schema.Value, Table: relation.Name.Value, Location: analysisLocation(relation.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.REDUNDANT_RELATION_ALIAS.REMOVE_REDUNDANCY", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				redundantRelationAliasSummaryMessage, nil, redundantRelationAliasReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, redundantRelationAliasDescriptionMessage, map[string]any{"Alias": relation.Alias.Value}))
	}
	return issues
}

type offsetPaginationRule struct{ maximumOffset int64 }

func (offsetPaginationRule) Name() string { return "PG.OFFSET_PAGINATION" }
func (offsetPaginationRule) SubRules() []string {
	return []string{"PG.OFFSET_PAGINATION.REVIEW_PAGINATION"}
}
func (offsetPaginationRule) Requirements() Requirement { return RequiresAST }
func (rule offsetPaginationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, limit := range ctx.Statement.Limits {
		if rule.maximumOffset <= 0 || !limit.OffsetKnown || limit.Offset <= 0 || limit.Offset > rule.maximumOffset {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, limit.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.OFFSET_PAGINATION", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "OFFSET_PAGINATION", Severity: analysis.SeverityNotice, Clause: "OFFSET",
			Schema: schema, Table: table, Location: analysisLocation(limit.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.OFFSET_PAGINATION.REVIEW_PAGINATION", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				offsetPaginationSummaryMessage, nil, offsetPaginationReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, offsetPaginationDescriptionMessage, map[string]any{"Offset": limit.Offset}))
	}
	return issues
}
