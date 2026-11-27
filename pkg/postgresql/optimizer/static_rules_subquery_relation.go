package optimizer

import (
	"fmt"
	"sort"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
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
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.SUBQUERY_COUNT_EXCEEDS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
		Type: "SUBQUERY_COUNT_EXCEEDS", Severity: analysis.SeverityWarning, Clause: "STATEMENT",
		Location: analysisLocation(ctx.Statement.Location),
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.SUBQUERY_COUNT_EXCEEDS.REVIEW_STRUCTURE", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			subqueryCountSummaryMessage, nil, subqueryCountReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, subqueryCountDescriptionMessage, map[string]any{
		"Count": count, "Maximum": rule.maximumCount,
	})}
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
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.SUBQUERY_DEPTH_EXCEEDS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
		Type: "SUBQUERY_DEPTH_EXCEEDS", Severity: analysis.SeverityWarning, Clause: "SUBQUERY",
		Location: analysisLocation(ctx.Statement.Location),
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.SUBQUERY_DEPTH_EXCEEDS.REVIEW_NESTING", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			subqueryDepthSummaryMessage, nil, subqueryDepthReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, subqueryDepthDescriptionMessage, map[string]any{
		"Depth": maximum, "Maximum": rule.maximumDepth,
	})}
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
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.SCALAR_SUBQUERY_PREDICATE", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "SCALAR_SUBQUERY_PREDICATE", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Location: analysisLocation(condition.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.SCALAR_SUBQUERY_PREDICATE.REVIEW_PLAN", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				scalarSubquerySummaryMessage, nil, scalarSubqueryReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, scalarSubqueryDescriptionMessage, nil))
		addScalarSourceGuidance(ctx, issues[len(issues)-1], condition.QueryBlockID, condition.Location)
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
		if columns, ok := ctx.Statement.NotInSubqueryNonNullInputs(condition); ok && len(columns) == 0 {
			continue
		}
		if ctx.Bound != nil && ctx.Bound.Statement == ctx.Statement && pgdb.NotInSubqueryOutputNotNull(ctx.Bound, condition, ctx.Relations) {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "NOT_IN_SUBQUERY_NULL_SEMANTICS", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.NOT_IN_SUBQUERY_NULL_SEMANTICS.VERIFY_NULLABILITY", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				notInSubquerySummaryMessage, nil, notInSubqueryReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, notInSubqueryDescriptionMessage, nil))
	}
	return issues
}

// EnrichStatic filters only the already-produced NOT IN findings whose exact
// subquery output is now proven non-null. It never reruns the syntax audit.
func (notInSubqueryNullSemanticsRule) EnrichStatic(ctx *AnalyzeContext, issues []*analysis.Issue) []*analysis.Issue {
	if ctx.Bound == nil || ctx.Bound.Statement != ctx.Statement {
		return issues
	}
	proven := make(map[int]bool)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind == parser.ConditionNotInSubquery && pgdb.NotInSubqueryOutputNotNull(ctx.Bound, condition, ctx.Relations) {
			proven[condition.Location.StartOffset] = true
		}
	}
	result := make([]*analysis.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue != nil && issue.Rule == "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" && issue.Location != nil && proven[issue.Location.StartOffset] {
			continue
		}
		result = append(result, issue)
	}
	return result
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
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.TOO_MANY_RELATIONS", Source: analysis.IssueSourceAST, Category: "COMPLEXITY",
			Type: "TOO_MANY_RELATIONS", Severity: analysis.SeverityWarning, Clause: "FROM",
			Schema: first.Schema.Value, Table: first.Name.Value, Location: analysisLocation(first.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.TOO_MANY_RELATIONS.REVIEW_JOIN_GRAPH", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				tooManyRelationsSummaryMessage, nil, tooManyRelationsReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, tooManyRelationsDescriptionMessage, map[string]any{
				"Count": len(relations), "Maximum": rule.maximumRelations,
			}))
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
			issues = append(issues, describe(&analysis.Issue{
				Rule: "PG.REPEATED_RELATION", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
				Type: "REPEATED_RELATION", Severity: analysis.SeverityNotice, Clause: "FROM",
				Schema: relation.Schema.Value, Table: relation.Name.Value, Location: analysisLocation(relation.Location),

				Suggestions: []*analysis.Suggestion{localizedSuggestion(
					"PG.REPEATED_RELATION.REVIEW_SELF_JOIN", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
					repeatedRelationSummaryMessage, nil, repeatedRelationReasonMessage, nil,
				)},
			},
				ctx.Catalog, ctx.Language, repeatedRelationDescriptionMessage, map[string]any{"Table": relation.Name.Value}))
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
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.MULTI_RELATION_DML", Source: analysis.IssueSourceAST, Category: "DML",
		Type: "MULTI_RELATION_DML", Severity: analysis.SeverityWarning, Clause: "DML_FROM",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.MULTI_RELATION_DML.REVIEW_SCOPE", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
			multiRelationDMLSummaryMessage, nil, multiRelationDMLReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, multiRelationDMLDescriptionMessage, map[string]any{"Kind": string(statement.Kind)})}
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
