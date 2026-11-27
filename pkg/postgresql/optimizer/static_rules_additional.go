package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type nullComparisonRule struct{}

func (nullComparisonRule) Name() string              { return "PG.NULL_COMPARISON" }
func (nullComparisonRule) SubRules() []string        { return []string{"PG.NULL_COMPARISON.REVIEW_SEMANTICS"} }
func (nullComparisonRule) Requirements() Requirement { return RequiresAST }
func (nullComparisonRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionNullComparison {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.NULL_COMPARISON", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "NULL_COMPARISON", Severity: analysis.SeverityCritical, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value,
			Location: analysisLocation(condition.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.NULL_COMPARISON.REVIEW_SEMANTICS", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				nullComparisonSummaryMessage, nil, nullComparisonReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, nullComparisonDescriptionMessage, map[string]any{"Operator": condition.Operator}))
	}
	return issues
}

type limitWithoutOrderRule struct{}

func (limitWithoutOrderRule) Name() string              { return "PG.LIMIT_WITHOUT_ORDER" }
func (limitWithoutOrderRule) SubRules() []string        { return []string{"PG.LIMIT_WITHOUT_ORDER.ADD_ORDER"} }
func (limitWithoutOrderRule) Requirements() Requirement { return RequiresAST }
func (limitWithoutOrderRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, limit := range ctx.Statement.Limits {
		if limit.All || limit.HasOrderBy || (!limit.CountPresent && !limit.OffsetPresent) {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, limit.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.LIMIT_WITHOUT_ORDER", Source: analysis.IssueSourceAST, Category: "DETERMINISM",
			Type: "LIMIT_WITHOUT_ORDER", Severity: analysis.SeverityWarning, Clause: "LIMIT",
			Schema: schema, Table: table, Location: analysisLocation(limit.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.LIMIT_WITHOUT_ORDER.ADD_ORDER", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				limitWithoutOrderSummaryMessage, nil, limitWithoutOrderReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, limitWithoutOrderDescriptionMessage, nil))
	}
	return issues
}

type limitExceedsRule struct{ maximumCount int64 }

func (limitExceedsRule) Name() string              { return "PG.LIMIT_EXCEEDS" }
func (limitExceedsRule) SubRules() []string        { return []string{"PG.LIMIT_EXCEEDS.REDUCE_BOUND"} }
func (limitExceedsRule) Requirements() Requirement { return RequiresAST }
func (rule limitExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumCount <= 0 {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	for _, limit := range ctx.Statement.Limits {
		if !limit.CountKnown || limit.Count <= rule.maximumCount {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, limit.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.LIMIT_EXCEEDS", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "LIMIT_EXCEEDS", Severity: analysis.SeverityWarning, Clause: "LIMIT",
			Schema: schema, Table: table, Location: analysisLocation(limit.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.LIMIT_EXCEEDS.REDUCE_BOUND", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				limitExceedsSummaryMessage, nil, limitExceedsReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, limitExceedsDescriptionMessage, map[string]any{
				"Count": limit.Count, "Maximum": rule.maximumCount,
			}))
	}
	return issues
}

type largeOffsetRule struct {
	warningThreshold  int64
	criticalThreshold int64
}

func (largeOffsetRule) Name() string              { return "PG.LARGE_OFFSET" }
func (largeOffsetRule) SubRules() []string        { return []string{"PG.LARGE_OFFSET.KEYSET_PAGINATION"} }
func (largeOffsetRule) Requirements() Requirement { return RequiresAST }
func (rule largeOffsetRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.warningThreshold <= 0 {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	for _, limit := range ctx.Statement.Limits {
		if !limit.OffsetKnown || limit.Offset <= rule.warningThreshold {
			continue
		}
		severity, threshold := analysis.SeverityWarning, rule.warningThreshold
		if rule.criticalThreshold > 0 && limit.Offset > rule.criticalThreshold {
			severity, threshold = analysis.SeverityError, rule.criticalThreshold
		}
		schema, table := relationForQueryBlock(ctx.Statement, limit.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.LARGE_OFFSET", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "LARGE_OFFSET", Severity: severity, Clause: "OFFSET",
			Schema: schema, Table: table, Location: analysisLocation(limit.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.LARGE_OFFSET.KEYSET_PAGINATION", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				largeOffsetSummaryMessage, nil, largeOffsetReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, largeOffsetDescriptionMessage, map[string]any{
				"Offset": limit.Offset, "Threshold": threshold,
			}))
	}
	return issues
}

type rowLockingRule struct{}

func (rowLockingRule) Name() string              { return "PG.ROW_LOCKING" }
func (rowLockingRule) SubRules() []string        { return []string{"PG.ROW_LOCKING.REVIEW_SCOPE"} }
func (rowLockingRule) Requirements() Requirement { return RequiresAST }
func (rowLockingRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0, len(ctx.Statement.RowLocks))
	for _, lock := range ctx.Statement.RowLocks {
		schema, table := relationForQueryBlock(ctx.Statement, lock.QueryBlockID)
		strength := lock.Strength
		if lock.WaitPolicy != "" {
			strength += " " + lock.WaitPolicy
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.ROW_LOCKING", Source: analysis.IssueSourceAST, Category: "CONCURRENCY",
			Type: "ROW_LOCKING", Severity: analysis.SeverityWarning, Clause: "LOCKING",
			Schema: schema, Table: table, Location: analysisLocation(ctx.Statement.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.ROW_LOCKING.REVIEW_SCOPE", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
				rowLockingSummaryMessage, nil, rowLockingReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, rowLockingDescriptionMessage, map[string]any{"Strength": strength}))
	}
	return issues
}

type insertWithoutColumnsRule struct{}

func (insertWithoutColumnsRule) Name() string { return "PG.INSERT_WITHOUT_COLUMNS" }
func (insertWithoutColumnsRule) SubRules() []string {
	return []string{"PG.INSERT_WITHOUT_COLUMNS.EXPLICIT_COLUMNS"}
}
func (insertWithoutColumnsRule) Requirements() Requirement { return RequiresAST }
func (insertWithoutColumnsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.Kind != parser.StatementInsert || statement.InsertColumnsSpecified || !statement.InsertSourcePresent {
		return nil
	}
	schema, table := relationForQueryBlock(statement, 0)
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.INSERT_WITHOUT_COLUMNS", Source: analysis.IssueSourceAST, Category: "DML",
		Type: "INSERT_WITHOUT_COLUMNS", Severity: analysis.SeverityWarning, Clause: "INSERT",
		Schema: schema, Table: table, Location: analysisLocation(statement.Location),
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.INSERT_WITHOUT_COLUMNS.EXPLICIT_COLUMNS", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			insertWithoutColumnsSummaryMessage, nil, insertWithoutColumnsReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, insertWithoutColumnsDescriptionMessage, nil)}
}

func relationForQueryBlock(statement *parser.Statement, queryBlockID int) (string, string) {
	if statement == nil {
		return "", ""
	}
	for _, relation := range statement.Relations {
		if relation.QueryBlockID == queryBlockID {
			return relation.Schema.Value, relation.Name.Value
		}
	}
	return "", ""
}

func analysisLocation(location parser.Location) *analysis.Location {
	return &analysis.Location{
		StartOffset: location.StartOffset, EndOffset: location.EndOffset,
		Line: location.Line, Column: location.Column,
	}
}
