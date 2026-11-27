package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func assessmentSubRules(kind string) []string { return []string{"PG." + kind + ".REVIEW"} }

func analyzeAssessment(ctx *AnalyzeContext, kind, category string, severity analysis.Severity) []*analysis.Issue {
	var issues []*analysis.Issue
	messages := assessmentMessages[kind]
	for _, fact := range ctx.Statement.StaticAuditFacts {
		if fact.Kind != kind {
			continue
		}
		// An unbound, unqualified column must not be attributed to the first table.
		issue := describe(&analysis.Issue{
			Rule: "PG." + kind, Source: analysis.IssueSourceAST, Category: category,
			Type: kind, Severity: severity, Clause: fact.Clause,
			Schema: fact.Column.Schema.Value, Table: fact.Column.Relation.Value,
			Column: fact.Column.Column.Value, Location: analysisLocation(fact.Location),
			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				assessmentSubRules(kind)[0], analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				messages[1], nil, messages[2], nil,
			)},
		}, ctx.Catalog, ctx.Language, messages[0], map[string]any{"Operator": fact.Operator})
		if kind == "SCALAR_SUBQUERY_PROJECTION" {
			addScalarSourceGuidance(ctx, issue, fact.QueryBlockID, fact.Location)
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
	return analyzeAssessment(ctx, "GROUP_BY_WITHOUT_ORDER", "SORT_GROUP", analysis.SeverityNotice)
}

type unqualifiedWhereColumnRule struct{}

func (unqualifiedWhereColumnRule) Name() string { return "PG.UNQUALIFIED_WHERE_COLUMN" }
func (unqualifiedWhereColumnRule) SubRules() []string {
	return assessmentSubRules("UNQUALIFIED_WHERE_COLUMN")
}
func (unqualifiedWhereColumnRule) Requirements() Requirement { return RequiresAST }
func (unqualifiedWhereColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "UNQUALIFIED_WHERE_COLUMN", "MAINTAINABILITY", analysis.SeverityNotice)
}

type unqualifiedProjectionColumnRule struct{}

func (unqualifiedProjectionColumnRule) Name() string { return "PG.UNQUALIFIED_PROJECTION_COLUMN" }
func (unqualifiedProjectionColumnRule) SubRules() []string {
	return assessmentSubRules("UNQUALIFIED_PROJECTION_COLUMN")
}
func (unqualifiedProjectionColumnRule) Requirements() Requirement { return RequiresAST }
func (unqualifiedProjectionColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "UNQUALIFIED_PROJECTION_COLUMN", "MAINTAINABILITY", analysis.SeverityNotice)
}

type negativePredicateRule struct{}

func (negativePredicateRule) Name() string              { return "PG.NEGATIVE_PREDICATE" }
func (negativePredicateRule) SubRules() []string        { return assessmentSubRules("NEGATIVE_PREDICATE") }
func (negativePredicateRule) Requirements() Requirement { return RequiresAST }
func (negativePredicateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "NEGATIVE_PREDICATE", "PERFORMANCE", analysis.SeverityWarning)
}

type recursiveCTEWithoutGuardRule struct{}

func (recursiveCTEWithoutGuardRule) Name() string { return "PG.RECURSIVE_CTE_WITHOUT_GUARD" }
func (recursiveCTEWithoutGuardRule) SubRules() []string {
	return assessmentSubRules("RECURSIVE_CTE_WITHOUT_GUARD")
}
func (recursiveCTEWithoutGuardRule) Requirements() Requirement { return RequiresAST }
func (recursiveCTEWithoutGuardRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "RECURSIVE_CTE_WITHOUT_GUARD", "CORRECTNESS", analysis.SeverityWarning)
}

type scalarSubqueryProjectionRule struct{}

func (scalarSubqueryProjectionRule) Name() string { return "PG.SCALAR_SUBQUERY_PROJECTION" }
func (scalarSubqueryProjectionRule) SubRules() []string {
	return assessmentSubRules("SCALAR_SUBQUERY_PROJECTION")
}
func (scalarSubqueryProjectionRule) Requirements() Requirement { return RequiresAST }
func (scalarSubqueryProjectionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "SCALAR_SUBQUERY_PROJECTION", "PERFORMANCE", analysis.SeverityWarning)
}

type implicitCrossJoinRule struct{}

func (implicitCrossJoinRule) Name() string              { return "PG.IMPLICIT_CROSS_JOIN" }
func (implicitCrossJoinRule) SubRules() []string        { return assessmentSubRules("IMPLICIT_CROSS_JOIN") }
func (implicitCrossJoinRule) Requirements() Requirement { return RequiresAST }
func (implicitCrossJoinRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "IMPLICIT_CROSS_JOIN", "CORRECTNESS", analysis.SeverityError)
}

type subqueryToJoinCandidateRule struct{}

func (subqueryToJoinCandidateRule) Name() string { return "PG.SUBQUERY_TO_JOIN_CANDIDATE" }
func (subqueryToJoinCandidateRule) SubRules() []string {
	return assessmentSubRules("SUBQUERY_TO_JOIN_CANDIDATE")
}
func (subqueryToJoinCandidateRule) Requirements() Requirement { return RequiresAST }
func (subqueryToJoinCandidateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeAssessment(ctx, "SUBQUERY_TO_JOIN_CANDIDATE", "PERFORMANCE", analysis.SeverityInfo)
}
