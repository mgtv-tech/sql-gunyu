package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

func assessmentSubRules(kind string) []string { return []string{"PG." + kind + ".REVIEW"} }

func analyzeAssessment(ctx *AnalyzeContext, kind, category string) []*analysis.Issue {
	var issues []*analysis.Issue
	messages := assessmentMessages[kind]
	for _, fact := range ctx.Statement.StaticAuditFacts {
		if fact.Kind != kind {
			continue
		}
		// An unbound, unqualified column must not be attributed to the first table.
		issue := &analysis.Issue{
			Rule: "PG." + kind, Source: analysis.IssueSourceAST, Category: category,
			Type: kind, Severity: analysis.SeverityInfo, Clause: fact.Clause,
			Schema: fact.Column.Schema.Value, Table: fact.Column.Relation.Value,
			Column: fact.Column.Column.Value, Location: analysisLocation(fact.Location),
			Description: localize(ctx.Catalog, ctx.Language, messages[0], map[string]any{"Operator": fact.Operator}),
			Suggestions: []*analysis.Suggestion{{ID: assessmentSubRules(kind)[0], Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, messages[1], nil), Reason: localize(ctx.Catalog, ctx.Language, messages[2], nil)}},
		}
		issues = append(issues, issue)
	}
	return issues
}

type groupByWithoutOrderRule struct{}

func (groupByWithoutOrderRule) Name() string { return "PG.GROUP_BY_WITHOUT_ORDER" }
func (groupByWithoutOrderRule) SubRules() []string {
	return assessmentSubRules("GROUP_BY_WITHOUT_ORDER")
}
func (groupByWithoutOrderRule) Requirements() Requirement { return RequiresAST }
func (groupByWithoutOrderRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "GROUP_BY_WITHOUT_ORDER", "SORT_GROUP")
}

type unqualifiedWhereColumnRule struct{}

func (unqualifiedWhereColumnRule) Name() string { return "PG.UNQUALIFIED_WHERE_COLUMN" }
func (unqualifiedWhereColumnRule) SubRules() []string {
	return assessmentSubRules("UNQUALIFIED_WHERE_COLUMN")
}
func (unqualifiedWhereColumnRule) Requirements() Requirement { return RequiresAST }
func (unqualifiedWhereColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "UNQUALIFIED_WHERE_COLUMN", "MAINTAINABILITY")
}

type unqualifiedProjectionColumnRule struct{}

func (unqualifiedProjectionColumnRule) Name() string { return "PG.UNQUALIFIED_PROJECTION_COLUMN" }
func (unqualifiedProjectionColumnRule) SubRules() []string {
	return assessmentSubRules("UNQUALIFIED_PROJECTION_COLUMN")
}
func (unqualifiedProjectionColumnRule) Requirements() Requirement { return RequiresAST }
func (unqualifiedProjectionColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "UNQUALIFIED_PROJECTION_COLUMN", "MAINTAINABILITY")
}

type negativePredicateRule struct{}

func (negativePredicateRule) Name() string              { return "PG.NEGATIVE_PREDICATE" }
func (negativePredicateRule) SubRules() []string        { return assessmentSubRules("NEGATIVE_PREDICATE") }
func (negativePredicateRule) Requirements() Requirement { return RequiresAST }
func (negativePredicateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "NEGATIVE_PREDICATE", "PERFORMANCE")
}

type recursiveCTEWithoutGuardRule struct{}

func (recursiveCTEWithoutGuardRule) Name() string { return "PG.RECURSIVE_CTE_WITHOUT_GUARD" }
func (recursiveCTEWithoutGuardRule) SubRules() []string {
	return assessmentSubRules("RECURSIVE_CTE_WITHOUT_GUARD")
}
func (recursiveCTEWithoutGuardRule) Requirements() Requirement { return RequiresAST }
func (recursiveCTEWithoutGuardRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "RECURSIVE_CTE_WITHOUT_GUARD", "CORRECTNESS")
}

type scalarSubqueryProjectionRule struct{}

func (scalarSubqueryProjectionRule) Name() string { return "PG.SCALAR_SUBQUERY_PROJECTION" }
func (scalarSubqueryProjectionRule) SubRules() []string {
	return assessmentSubRules("SCALAR_SUBQUERY_PROJECTION")
}
func (scalarSubqueryProjectionRule) Requirements() Requirement { return RequiresAST }
func (scalarSubqueryProjectionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "SCALAR_SUBQUERY_PROJECTION", "PERFORMANCE")
}

type implicitCrossJoinRule struct{}

func (implicitCrossJoinRule) Name() string              { return "PG.IMPLICIT_CROSS_JOIN" }
func (implicitCrossJoinRule) SubRules() []string        { return assessmentSubRules("IMPLICIT_CROSS_JOIN") }
func (implicitCrossJoinRule) Requirements() Requirement { return RequiresAST }
func (implicitCrossJoinRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "IMPLICIT_CROSS_JOIN", "CORRECTNESS")
}

type subqueryToJoinCandidateRule struct{}

func (subqueryToJoinCandidateRule) Name() string { return "PG.SUBQUERY_TO_JOIN_CANDIDATE" }
func (subqueryToJoinCandidateRule) SubRules() []string {
	return assessmentSubRules("SUBQUERY_TO_JOIN_CANDIDATE")
}
func (subqueryToJoinCandidateRule) Requirements() Requirement { return RequiresAST }
func (subqueryToJoinCandidateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "SUBQUERY_TO_JOIN_CANDIDATE", "PERFORMANCE")
}
