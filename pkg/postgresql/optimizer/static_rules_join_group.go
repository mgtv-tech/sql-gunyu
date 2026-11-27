package optimizer

import (
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type crossJoinRule struct{}

func (crossJoinRule) Name() string              { return "PG.CROSS_JOIN" }
func (crossJoinRule) SubRules() []string        { return []string{"PG.CROSS_JOIN.REVIEW_PRODUCT"} }
func (crossJoinRule) Requirements() Requirement { return RequiresAST }
func (crossJoinRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, join := range ctx.Statement.JoinClauses {
		if !join.Cross {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, join.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.CROSS_JOIN", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "CROSS_JOIN", Severity: analysis.SeverityError, Clause: "JOIN",
			Schema: schema, Table: table, Location: analysisLocation(join.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.CROSS_JOIN.REVIEW_PRODUCT", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				crossJoinSummaryMessage, nil, crossJoinReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, crossJoinDescriptionMessage, nil))
	}
	return issues
}

type unqualifiedJoinColumnRule struct{}

func (unqualifiedJoinColumnRule) Name() string { return "PG.UNQUALIFIED_JOIN_COLUMN" }
func (unqualifiedJoinColumnRule) SubRules() []string {
	return []string{"PG.UNQUALIFIED_JOIN_COLUMN.QUALIFY_COLUMN"}
}
func (unqualifiedJoinColumnRule) Requirements() Requirement { return RequiresAST }
func (unqualifiedJoinColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, join := range ctx.Statement.JoinClauses {
		for _, column := range join.UnqualifiedColumns {
			schema, table := relationForQueryBlock(ctx.Statement, join.QueryBlockID)
			issues = append(issues, describe(&analysis.Issue{
				Rule: "PG.UNQUALIFIED_JOIN_COLUMN", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
				Type: "UNQUALIFIED_JOIN_COLUMN", Severity: analysis.SeverityNotice, Clause: "JOIN_ON",
				Schema: schema, Table: table, Column: column.Column.Value, Location: analysisLocation(column.Location),

				Suggestions: []*analysis.Suggestion{localizedSuggestion(
					"PG.UNQUALIFIED_JOIN_COLUMN.QUALIFY_COLUMN", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
					unqualifiedJoinColumnSummaryMessage, nil, unqualifiedJoinColumnReasonMessage, nil,
				)},
			},
				ctx.Catalog, ctx.Language, unqualifiedJoinColumnDescriptionMessage, map[string]any{"Column": column.Column.Value}))
		}
	}
	return issues
}

type groupByDifferentRelationsRule struct{}

func (groupByDifferentRelationsRule) Name() string { return "PG.GROUP_BY_DIFFERENT_RELATIONS" }
func (groupByDifferentRelationsRule) SubRules() []string {
	return []string{"PG.GROUP_BY_DIFFERENT_RELATIONS.REVIEW_PLAN"}
}
func (groupByDifferentRelationsRule) Requirements() Requirement { return RequiresAST }
func (groupByDifferentRelationsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	byBlock := make(map[int][]parser.ClauseTerm)
	for _, term := range ctx.Statement.GroupByTerms {
		byBlock[term.QueryBlockID] = append(byBlock[term.QueryBlockID], term)
	}
	blockIDs := make([]int, 0, len(byBlock))
	for blockID := range byBlock {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Ints(blockIDs)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range blockIDs {
		relationSet := make(map[string]struct{})
		for _, term := range byBlock[blockID] {
			if term.Kind == parser.ClauseTermColumn && term.Column.Relation.Value != "" {
				relationSet[term.Column.Relation.Value] = struct{}{}
			}
		}
		if len(relationSet) < 2 {
			continue
		}
		relations := make([]string, 0, len(relationSet))
		for relation := range relationSet {
			relations = append(relations, relation)
		}
		sort.Strings(relations)
		schema, table := relationForQueryBlock(ctx.Statement, blockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.GROUP_BY_DIFFERENT_RELATIONS", Source: analysis.IssueSourceAST, Category: "SORT_GROUP",
			Type: "GROUP_BY_DIFFERENT_RELATIONS", Severity: analysis.SeverityWarning, Clause: "GROUP_BY",
			Schema: schema, Table: table, Location: analysisLocation(byBlock[blockID][0].Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.GROUP_BY_DIFFERENT_RELATIONS.REVIEW_PLAN", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
				groupByDifferentRelationsSummaryMessage, nil, groupByDifferentRelationsReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, groupByDifferentRelationsDescriptionMessage, map[string]any{"Relations": strings.Join(relations, ", ")}))
	}
	return issues
}

type orderByConstantRule struct{}

func (orderByConstantRule) Name() string              { return "PG.ORDER_BY_CONSTANT" }
func (orderByConstantRule) SubRules() []string        { return []string{"PG.ORDER_BY_CONSTANT.REVIEW_TERM"} }
func (orderByConstantRule) Requirements() Requirement { return RequiresAST }
func (orderByConstantRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, term := range ctx.Statement.OrderByTerms {
		if term.Kind != parser.ClauseTermConstant || term.Positional {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, term.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.ORDER_BY_CONSTANT", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
			Type: "ORDER_BY_CONSTANT", Severity: analysis.SeverityNotice, Clause: "ORDER_BY",
			Schema: schema, Table: table, Location: analysisLocation(term.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.ORDER_BY_CONSTANT.REVIEW_TERM", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				orderByConstantSummaryMessage, nil, orderByConstantReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, orderByConstantDescriptionMessage, nil))
	}
	return issues
}

type mixedOrderDirectionsRule struct{}

func (mixedOrderDirectionsRule) Name() string { return "PG.MIXED_ORDER_DIRECTIONS" }
func (mixedOrderDirectionsRule) SubRules() []string {
	return []string{"PG.MIXED_ORDER_DIRECTIONS.REVIEW_ORDER"}
}
func (mixedOrderDirectionsRule) Requirements() Requirement { return RequiresAST }
func (mixedOrderDirectionsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	byBlock := make(map[int][]parser.ClauseTerm)
	for _, term := range ctx.Statement.OrderByTerms {
		byBlock[term.QueryBlockID] = append(byBlock[term.QueryBlockID], term)
	}
	blockIDs := make([]int, 0, len(byBlock))
	for blockID := range byBlock {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Ints(blockIDs)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range blockIDs {
		hasAscending, hasDescending := false, false
		for _, term := range byBlock[blockID] {
			hasAscending = hasAscending || term.Direction == "ASC"
			hasDescending = hasDescending || term.Direction == "DESC"
		}
		if !hasAscending || !hasDescending {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, blockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.MIXED_ORDER_DIRECTIONS", Source: analysis.IssueSourceAST, Category: "SORT_GROUP",
			Type: "MIXED_ORDER_DIRECTIONS", Severity: analysis.SeverityNotice, Clause: "ORDER_BY",
			Schema: schema, Table: table, Location: analysisLocation(byBlock[blockID][0].Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.MIXED_ORDER_DIRECTIONS.REVIEW_ORDER", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
				mixedOrderDirectionsSummaryMessage, nil, mixedOrderDirectionsReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, mixedOrderDirectionsDescriptionMessage, nil))
	}
	return issues
}
