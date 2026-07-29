package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type notInListContainsNullRule struct{}

func (notInListContainsNullRule) Name() string { return "PG.NOT_IN_LIST_CONTAINS_NULL" }
func (notInListContainsNullRule) SubRules() []string {
	return []string{"PG.NOT_IN_LIST_CONTAINS_NULL.REVIEW_SEMANTICS"}
}
func (notInListContainsNullRule) Requirements() Requirement { return RequiresAST }
func (notInListContainsNullRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionINList || !condition.Negated || !condition.ContainsNull {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.NOT_IN_LIST_CONTAINS_NULL", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "NOT_IN_LIST_CONTAINS_NULL", Severity: analysis.SeverityCritical, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, notInListNullDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.NOT_IN_LIST_CONTAINS_NULL.REVIEW_SEMANTICS", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, notInListNullSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, notInListNullReasonMessage, nil),
			}},
		})
	}
	return issues
}

type insertValueCountMismatchRule struct{}

func (insertValueCountMismatchRule) Name() string { return "PG.INSERT_VALUE_COUNT_MISMATCH" }
func (insertValueCountMismatchRule) SubRules() []string {
	return []string{"PG.INSERT_VALUE_COUNT_MISMATCH.CORRECT_ROW_WIDTH"}
}
func (insertValueCountMismatchRule) Requirements() Requirement { return RequiresAST }
func (insertValueCountMismatchRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementInsert || statement.InsertTargetColumnCount == 0 || len(statement.InsertRowValueCounts) == 0 {
		return nil
	}
	actual := 0
	for _, count := range statement.InsertRowValueCounts {
		if count != statement.InsertTargetColumnCount {
			actual = count
			break
		}
	}
	if actual == 0 {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.INSERT_VALUE_COUNT_MISMATCH", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
		Type: "INSERT_VALUE_COUNT_MISMATCH", Severity: analysis.SeverityCritical, Clause: "VALUES",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, insertValueCountDescriptionMessage, map[string]any{
			"Columns": statement.InsertTargetColumnCount, "Values": actual,
		}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.INSERT_VALUE_COUNT_MISMATCH.CORRECT_ROW_WIDTH", Type: analysis.SuggestionRewrite,
			Summary: localize(ctx.Catalog, ctx.Language, insertValueCountSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, insertValueCountReasonMessage, nil),
		}},
	}}
}

type insertTooManyRowsRule struct{ maximumRows int }

func (insertTooManyRowsRule) Name() string { return "PG.INSERT_TOO_MANY_ROWS" }
func (insertTooManyRowsRule) SubRules() []string {
	return []string{"PG.INSERT_TOO_MANY_ROWS.REVIEW_BATCH"}
}
func (insertTooManyRowsRule) Requirements() Requirement { return RequiresAST }
func (rule insertTooManyRowsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	count := len(statement.InsertRowValueCounts)
	if rule.maximumRows <= 0 || statement.Kind != parser.StatementInsert || count <= rule.maximumRows {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.INSERT_TOO_MANY_ROWS", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
		Type: "INSERT_TOO_MANY_ROWS", Severity: analysis.SeverityWarning, Clause: "VALUES",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, insertTooManyRowsDescriptionMessage, map[string]any{
			"Rows": count, "Maximum": rule.maximumRows,
		}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.INSERT_TOO_MANY_ROWS.REVIEW_BATCH", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, insertTooManyRowsSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, insertTooManyRowsReasonMessage, nil),
		}},
	}}
}

type onConflictUpdateRule struct{}

func (onConflictUpdateRule) Name() string { return "PG.ON_CONFLICT_UPDATE" }
func (onConflictUpdateRule) SubRules() []string {
	return []string{"PG.ON_CONFLICT_UPDATE.REVIEW_CONCURRENCY"}
}
func (onConflictUpdateRule) Requirements() Requirement { return RequiresAST }
func (onConflictUpdateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementInsert || statement.OnConflictAction != parser.OnConflictUpdate {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.ON_CONFLICT_UPDATE", Source: analysis.IssueSourceAST, Category: "CONCURRENCY",
		Type: "ON_CONFLICT_UPDATE", Severity: analysis.SeverityWarning, Clause: "ON_CONFLICT",
		Schema: schema, Table: table, Location: analysisLocation(statement.OnConflictLocation),
		Description: localize(ctx.Catalog, ctx.Language, onConflictUpdateDescriptionMessage, nil),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.ON_CONFLICT_UPDATE.REVIEW_CONCURRENCY", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, onConflictUpdateSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, onConflictUpdateReasonMessage, nil),
		}},
	}}
}

type mergeStatementRule struct{}

func (mergeStatementRule) Name() string              { return "PG.MERGE_STATEMENT" }
func (mergeStatementRule) SubRules() []string        { return []string{"PG.MERGE_STATEMENT.REVIEW_ACTIONS"} }
func (mergeStatementRule) Requirements() Requirement { return RequiresAST }
func (mergeStatementRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementMerge || !statement.HasFeature(parser.FeatureMerge) {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{{
		Rule: "PG.MERGE_STATEMENT", Source: analysis.IssueSourceAST, Category: "DML",
		Type: "MERGE_STATEMENT", Severity: analysis.SeverityWarning, Clause: "MERGE",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, mergeStatementDescriptionMessage, nil),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.MERGE_STATEMENT.REVIEW_ACTIONS", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, mergeStatementSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, mergeStatementReasonMessage, nil),
		}},
	}}
}

type setOperationDeduplicationRule struct{}

func (setOperationDeduplicationRule) Name() string { return "PG.SET_OPERATION_DEDUPLICATION" }
func (setOperationDeduplicationRule) SubRules() []string {
	return []string{"PG.SET_OPERATION_DEDUPLICATION.REVIEW_DUPLICATES"}
}
func (setOperationDeduplicationRule) Requirements() Requirement { return RequiresAST }
func (setOperationDeduplicationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	operation := ""
	for _, term := range ctx.Statement.SetOperations {
		if !term.All {
			operation = term.Operation
			break
		}
	}
	if operation == "" {
		return nil
	}
	return []*analysis.Issue{{
		Rule: "PG.SET_OPERATION_DEDUPLICATION", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
		Type: "SET_OPERATION_DEDUPLICATION", Severity: analysis.SeverityWarning, Clause: "SET_OPERATION",
		Location:    analysisLocation(ctx.Statement.Location),
		Description: localize(ctx.Catalog, ctx.Language, setOperationDedupDescriptionMessage, map[string]any{"Operation": operation}),
		Suggestions: []*analysis.Suggestion{{
			ID: "PG.SET_OPERATION_DEDUPLICATION.REVIEW_DUPLICATES", Type: analysis.SuggestionRewrite,
			Summary: localize(ctx.Catalog, ctx.Language, setOperationDedupSummaryMessage, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, setOperationDedupReasonMessage, nil),
		}},
	}}
}
