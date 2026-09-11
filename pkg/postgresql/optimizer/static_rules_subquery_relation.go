package optimizer

import (
	"fmt"
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type subqueryCountExceedsRule struct{ maximumCount int }

func (subqueryCountExceedsRule) Name() string { return "PG.SUBQUERY_COUNT_EXCEEDS" }
func (subqueryCountExceedsRule) SubRules() []string {
	return []string{"PG.SUBQUERY_COUNT_EXCEEDS.REVIEW_STRUCTURE"}
}
func (subqueryCountExceedsRule) Requirements() Requirement { return RequiresAST }
func (rule subqueryCountExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumCount <= 0 {
		return nil
	}
	count := 0
	for _, block := range ctx.Statement.QueryBlocks {
		if auditedSubqueryOrigin(block.Origin) {
			count++
		}
	}
	if count <= rule.maximumCount {
		return nil
	}
	return []*analysis.Issue{{
		Rule: "PG.SUBQUERY_COUNT_EXCEEDS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
		Type: "SUBQUERY_COUNT_EXCEEDS", Severity: analysis.SeverityWarning, Clause: "STATEMENT",
		Location: analysisLocation(ctx.Statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, subqueryCountDescriptionMessage, map[string]any{
			"Count": count, "Maximum": rule.maximumCount,
		}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.SUBQUERY_COUNT_EXCEEDS.REVIEW_STRUCTURE", Type: analysis.SuggestionRewrite,
			Summary: localize(ctx.Catalog, ctx.Language, subqueryCountSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, subqueryCountReasonMessage, nil),
		}},
	}}
}

type subqueryDepthExceedsRule struct{ maximumDepth int }

func (subqueryDepthExceedsRule) Name() string { return "PG.SUBQUERY_DEPTH_EXCEEDS" }
func (subqueryDepthExceedsRule) SubRules() []string {
	return []string{"PG.SUBQUERY_DEPTH_EXCEEDS.REVIEW_NESTING"}
}
func (subqueryDepthExceedsRule) Requirements() Requirement { return RequiresAST }
func (rule subqueryDepthExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumDepth <= 0 {
		return nil
	}
	blocks := make(map[int]parser.QueryBlock, len(ctx.Statement.QueryBlocks))
	for _, block := range ctx.Statement.QueryBlocks {
		blocks[block.ID] = block
	}
	maximum := 0
	for _, block := range ctx.Statement.QueryBlocks {
		depth := queryBlockSubqueryDepth(block, blocks)
		if depth > maximum {
			maximum = depth
		}
	}
	if maximum <= rule.maximumDepth {
		return nil
	}
	return []*analysis.Issue{{
		Rule: "PG.SUBQUERY_DEPTH_EXCEEDS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
		Type: "SUBQUERY_DEPTH_EXCEEDS", Severity: analysis.SeverityWarning, Clause: "SUBQUERY",
		Location: analysisLocation(ctx.Statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, subqueryDepthDescriptionMessage, map[string]any{
			"Depth": maximum, "Maximum": rule.maximumDepth,
		}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.SUBQUERY_DEPTH_EXCEEDS.REVIEW_NESTING", Type: analysis.SuggestionRewrite,
			Summary: localize(ctx.Catalog, ctx.Language, subqueryDepthSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, subqueryDepthReasonMessage, nil),
		}},
	}}
}

func auditedSubqueryOrigin(origin parser.QueryBlockOrigin) bool {
	switch origin {
	case parser.QueryBlockCTE, parser.QueryBlockDerived, parser.QueryBlockSubLink, parser.QueryBlockOther:
		return true
	default:
		return false
	}
}

func queryBlockSubqueryDepth(block parser.QueryBlock, blocks map[int]parser.QueryBlock) int {
	depth := 0
	seen := make(map[int]struct{})
	for {
		if _, duplicate := seen[block.ID]; duplicate {
			return depth
		}
		seen[block.ID] = struct{}{}
		if auditedSubqueryOrigin(block.Origin) {
			depth++
		}
		if block.ParentID < 0 {
			return depth
		}
		parent, ok := blocks[block.ParentID]
		if !ok {
			return depth
		}
		block = parent
	}
}

type scalarSubqueryPredicateRule struct{}

func (scalarSubqueryPredicateRule) Name() string { return "PG.SCALAR_SUBQUERY_PREDICATE" }
func (scalarSubqueryPredicateRule) SubRules() []string {
	return []string{"PG.SCALAR_SUBQUERY_PREDICATE.REVIEW_PLAN"}
}
func (scalarSubqueryPredicateRule) Requirements() Requirement { return RequiresAST }
func (scalarSubqueryPredicateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionScalarSubquery {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, condition.QueryBlockID)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.SCALAR_SUBQUERY_PREDICATE", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "SCALAR_SUBQUERY_PREDICATE", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, scalarSubqueryDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.SCALAR_SUBQUERY_PREDICATE.REVIEW_PLAN", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, scalarSubquerySummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, scalarSubqueryReasonMessage, nil),
			}},
		})
	}
	return issues
}

type notInSubqueryNullSemanticsRule struct{}

func (notInSubqueryNullSemanticsRule) Name() string { return "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" }
func (notInSubqueryNullSemanticsRule) SubRules() []string {
	return []string{"PG.NOT_IN_SUBQUERY_NULL_SEMANTICS.VERIFY_NULLABILITY"}
}
func (notInSubqueryNullSemanticsRule) Requirements() Requirement { return RequiresAST }
func (notInSubqueryNullSemanticsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionNotInSubquery {
			continue
		}
		if ctx.Bound != nil && ctx.Bound.Statement == ctx.Statement && pgdb.NotInSubqueryOutputNotNull(ctx.Bound, condition, ctx.Relations) {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "NOT_IN_SUBQUERY_NULL_SEMANTICS", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, notInSubqueryDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS.VERIFY_NULLABILITY", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, notInSubquerySummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, notInSubqueryReasonMessage, nil),
			}},
		})
	}
	return issues
}

type tooManyRelationsRule struct{ maximumRelations int }

func (tooManyRelationsRule) Name() string { return "PG.TOO_MANY_RELATIONS" }
func (tooManyRelationsRule) SubRules() []string {
	return []string{"PG.TOO_MANY_RELATIONS.REVIEW_JOIN_GRAPH"}
}
func (tooManyRelationsRule) Requirements() Requirement { return RequiresAST }
func (rule tooManyRelationsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumRelations <= 0 {
		return nil
	}
	byBlock := relationsByQueryBlock(ctx.Statement.Relations)
	blockIDs := sortedRelationBlockIDs(byBlock)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range blockIDs {
		relations := byBlock[blockID]
		if len(relations) <= rule.maximumRelations {
			continue
		}
		first := relations[0]
		issues = append(issues, &analysis.Issue{
			Rule: "PG.TOO_MANY_RELATIONS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
			Type: "TOO_MANY_RELATIONS", Severity: analysis.SeverityWarning, Clause: "FROM",
			Schema: first.Schema.Value, Table: first.Name.Value, Location: analysisLocation(first.Location),
			Description: localize(ctx.Catalog, ctx.Language, tooManyRelationsDescriptionMessage, map[string]any{
				"Count": len(relations), "Maximum": rule.maximumRelations,
			}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.TOO_MANY_RELATIONS.REVIEW_JOIN_GRAPH", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, tooManyRelationsSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, tooManyRelationsReasonMessage, nil),
			}},
		})
	}
	return issues
}

type repeatedRelationRule struct{}

func (repeatedRelationRule) Name() string { return "PG.REPEATED_RELATION" }
func (repeatedRelationRule) SubRules() []string {
	return []string{"PG.REPEATED_RELATION.REVIEW_SELF_JOIN"}
}
func (repeatedRelationRule) Requirements() Requirement { return RequiresAST }
func (repeatedRelationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	byBlock := relationsByQueryBlock(ctx.Statement.Relations)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range sortedRelationBlockIDs(byBlock) {
		seen := make(map[string]struct{})
		for _, relation := range byBlock[blockID] {
			key := fmt.Sprintf("%s\x00%s\x00%s", relation.Catalog.Value, relation.Schema.Value, relation.Name.Value)
			if relation.Name.Value == "" {
				continue
			}
			if _, duplicate := seen[key]; !duplicate {
				seen[key] = struct{}{}
				continue
			}
			issues = append(issues, &analysis.Issue{
				Rule: "PG.REPEATED_RELATION", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
				Type: "REPEATED_RELATION", Severity: analysis.SeverityInfo, Clause: "FROM",
				Schema: relation.Schema.Value, Table: relation.Name.Value, Location: analysisLocation(relation.Location),
				Description: localize(ctx.Catalog, ctx.Language, repeatedRelationDescriptionMessage, map[string]any{"Table": relation.Name.Value}),
				Suggestions: []*analysis.Suggestion{{
					ID: "PG.REPEATED_RELATION.REVIEW_SELF_JOIN", Type: analysis.SuggestionRewrite,
					Summary: localize(ctx.Catalog, ctx.Language, repeatedRelationSummaryMessage, nil),
					Reason:  localize(ctx.Catalog, ctx.Language, repeatedRelationReasonMessage, nil),
				}},
			})
		}
	}
	return issues
}

type multiRelationDMLRule struct{}

func (multiRelationDMLRule) Name() string { return "PG.MULTI_RELATION_DML" }
func (multiRelationDMLRule) SubRules() []string {
	return []string{"PG.MULTI_RELATION_DML.REVIEW_SCOPE"}
}
func (multiRelationDMLRule) Requirements() Requirement { return RequiresAST }
func (multiRelationDMLRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementUpdate && statement.Kind != parser.StatementDelete {
		return nil
	}
	if !statement.HasFeature(parser.FeatureUpdateFrom) && !statement.HasFeature(parser.FeatureDeleteUsing) {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.MULTI_RELATION_DML", Source: analysis.IssueSourceAST, Category: "DML",
		Type: "MULTI_RELATION_DML", Severity: analysis.SeverityWarning, Clause: "DML_FROM",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, multiRelationDMLDescriptionMessage, map[string]any{"Kind": string(statement.Kind)}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.MULTI_RELATION_DML.REVIEW_SCOPE", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, multiRelationDMLSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, multiRelationDMLReasonMessage, nil),
		}},
	}}
}

func relationsByQueryBlock(relations []parser.RelationRef) map[int][]parser.RelationRef {
	result := make(map[int][]parser.RelationRef)
	for _, relation := range relations {
		result[relation.QueryBlockID] = append(result[relation.QueryBlockID], relation)
	}
	return result
}

func sortedRelationBlockIDs(byBlock map[int][]parser.RelationRef) []int {
	result := make([]int, 0, len(byBlock))
	for blockID := range byBlock {
		result = append(result, blockID)
	}
	sort.Ints(result)
	return result
}
