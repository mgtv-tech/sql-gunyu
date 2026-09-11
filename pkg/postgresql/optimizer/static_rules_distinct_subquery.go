package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type subqueryLimitRule struct{}

func (subqueryLimitRule) Name() string              { return "PG.SUBQUERY_LIMIT" }
func (subqueryLimitRule) SubRules() []string        { return []string{"PG.SUBQUERY_LIMIT.REVIEW_SEMANTICS"} }
func (subqueryLimitRule) Requirements() Requirement { return RequiresAST }
func (subqueryLimitRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	origins := make(map[int]parser.QueryBlockOrigin, len(ctx.Statement.QueryBlocks))
	for _, block := range ctx.Statement.QueryBlocks {
		origins[block.ID] = block.Origin
	}
	issues := make([]*analysis.Issue, 0)
	for _, limit := range ctx.Statement.Limits {
		if !auditedSubqueryOrigin(origins[limit.QueryBlockID]) {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, limit.QueryBlockID)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.SUBQUERY_LIMIT", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "SUBQUERY_LIMIT", Severity: analysis.SeverityWarning, Clause: "SUBQUERY_LIMIT",
			Schema: schema, Table: table, Location: analysisLocation(limit.Location),
			Description: localize(ctx.Catalog, ctx.Language, subqueryLimitDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.SUBQUERY_LIMIT.REVIEW_SEMANTICS", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, subqueryLimitSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, subqueryLimitReasonMessage, nil),
			}},
		})
	}
	return issues
}

type dmlSubqueryRule struct{}

func (dmlSubqueryRule) Name() string              { return "PG.DML_SUBQUERY" }
func (dmlSubqueryRule) SubRules() []string        { return []string{"PG.DML_SUBQUERY.REVIEW_PLAN"} }
func (dmlSubqueryRule) Requirements() Requirement { return RequiresAST }
func (dmlSubqueryRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementUpdate && statement.Kind != parser.StatementDelete {
		return nil
	}
	for _, block := range statement.QueryBlocks {
		if !auditedSubqueryOrigin(block.Origin) {
			continue
		}
		schema, table := relationForQueryBlock(statement, 0)
		return []*analysis.Issue{{
			Rule: "PG.DML_SUBQUERY", Source: analysis.IssueSourceAST, Category: "DML",
			Type: "DML_SUBQUERY", Severity: analysis.SeverityWarning, Clause: "DML_SUBQUERY",
			Schema: schema, Table: table, Location: analysisLocation(statement.Location),
			Description: localize(ctx.Catalog, ctx.Language, dmlSubqueryDescriptionMessage, map[string]any{"Kind": string(statement.Kind)}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.DML_SUBQUERY.REVIEW_PLAN", Type: analysis.SuggestionConfiguration,
				Summary: localize(ctx.Catalog, ctx.Language, dmlSubquerySummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, dmlSubqueryReasonMessage, nil),
			}},
		}}
	}
	return nil
}

type insertSelectRule struct{}

func (insertSelectRule) Name() string              { return "PG.INSERT_SELECT" }
func (insertSelectRule) SubRules() []string        { return []string{"PG.INSERT_SELECT.REVIEW_WRITE"} }
func (insertSelectRule) Requirements() Requirement { return RequiresAST }
func (insertSelectRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementInsert || !statement.InsertSelectSource {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.INSERT_SELECT", Source: analysis.IssueSourceAST, Category: "DML",
		Type: "INSERT_SELECT", Severity: analysis.SeverityWarning, Clause: "INSERT_SELECT",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, insertSelectDescriptionMessage, nil),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.INSERT_SELECT.REVIEW_WRITE", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, insertSelectSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, insertSelectReasonMessage, nil),
		}},
	}}
}

type selectDistinctRule struct{}

func (selectDistinctRule) Name() string { return "PG.SELECT_DISTINCT" }
func (selectDistinctRule) SubRules() []string {
	return []string{"PG.SELECT_DISTINCT.REVIEW_DUPLICATES"}
}
func (selectDistinctRule) Requirements() Requirement { return RequiresAST }
func (selectDistinctRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, clause := range ctx.Statement.SelectClauses {
		if !clause.Distinct || clause.DistinctOn {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, clause.QueryBlockID)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.SELECT_DISTINCT", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "SELECT_DISTINCT", Severity: analysis.SeverityInfo, Clause: "DISTINCT",
			Schema: schema, Table: table, Location: analysisLocation(ctx.Statement.Location),
			Description: localize(ctx.Catalog, ctx.Language, selectDistinctDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.SELECT_DISTINCT.REVIEW_DUPLICATES", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, selectDistinctSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, selectDistinctReasonMessage, nil),
			}},
		})
	}
	return issues
}

type distinctOnWithoutOrderRule struct{}

func (distinctOnWithoutOrderRule) Name() string { return "PG.DISTINCT_ON_WITHOUT_ORDER" }
func (distinctOnWithoutOrderRule) SubRules() []string {
	return []string{"PG.DISTINCT_ON_WITHOUT_ORDER.ADD_DETERMINISTIC_ORDER"}
}
func (distinctOnWithoutOrderRule) Requirements() Requirement { return RequiresAST }
func (distinctOnWithoutOrderRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, clause := range ctx.Statement.SelectClauses {
		if !clause.DistinctOn || clause.HasOrderBy {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, clause.QueryBlockID)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.DISTINCT_ON_WITHOUT_ORDER", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "DISTINCT_ON_WITHOUT_ORDER", Severity: analysis.SeverityWarning, Clause: "DISTINCT_ON",
			Schema: schema, Table: table, Location: analysisLocation(ctx.Statement.Location),
			Description: localize(ctx.Catalog, ctx.Language, distinctOnWithoutOrderDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.DISTINCT_ON_WITHOUT_ORDER.ADD_DETERMINISTIC_ORDER", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, distinctOnWithoutOrderSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, distinctOnWithoutOrderReasonMessage, nil),
			}},
		})
	}
	return issues
}

type distinctOnOrderMismatchRule struct{}

func (distinctOnOrderMismatchRule) Name() string { return "PG.DISTINCT_ON_ORDER_MISMATCH" }
func (distinctOnOrderMismatchRule) SubRules() []string {
	return []string{"PG.DISTINCT_ON_ORDER_MISMATCH.ALIGN_ORDER"}
}
func (distinctOnOrderMismatchRule) Requirements() Requirement { return RequiresAST }
func (distinctOnOrderMismatchRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	for _, clause := range ctx.Statement.SelectClauses {
		if !clause.DistinctOn || !clause.HasOrderBy || len(clause.DistinctOnFingerprints) == 0 {
			continue
		}
		if distinctOnOrderMatches(clause.DistinctOnFingerprints, clause.OrderByFingerprints) {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, clause.QueryBlockID)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.DISTINCT_ON_ORDER_MISMATCH", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "DISTINCT_ON_ORDER_MISMATCH", Severity: analysis.SeverityCritical, Clause: "DISTINCT_ON",
			Schema: schema, Table: table, Location: analysisLocation(ctx.Statement.Location),
			Description: localize(ctx.Catalog, ctx.Language, distinctOnOrderMismatchDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.DISTINCT_ON_ORDER_MISMATCH.ALIGN_ORDER", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, distinctOnOrderMismatchSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, distinctOnOrderMismatchReasonMessage, nil),
			}},
		})
	}
	return issues
}

func distinctOnOrderMatches(on, order []string) bool {
	if len(order) < len(on) {
		return false
	}
	for i, fingerprint := range on {
		if fingerprint == "" || order[i] != fingerprint {
			return false
		}
	}
	return true
}

type sameColumnComparisonRule struct{}

func (sameColumnComparisonRule) Name() string { return "PG.SAME_COLUMN_COMPARISON" }
func (sameColumnComparisonRule) SubRules() []string {
	return []string{"PG.SAME_COLUMN_COMPARISON.REVIEW_PREDICATE"}
}
func (sameColumnComparisonRule) Requirements() Requirement { return RequiresAST }
func (sameColumnComparisonRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionSameColumnComparison {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.SAME_COLUMN_COMPARISON", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "SAME_COLUMN_COMPARISON", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, sameColumnComparisonDescriptionMessage, map[string]any{"Operator": condition.Operator}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.SAME_COLUMN_COMPARISON.REVIEW_PREDICATE", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, sameColumnComparisonSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, sameColumnComparisonReasonMessage, nil),
			}},
		})
	}
	return issues
}
