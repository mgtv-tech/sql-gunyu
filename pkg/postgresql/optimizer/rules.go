package optimizer

import (
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type selectStarRule struct{}

func (selectStarRule) Name() string              { return "PG.SELECT_STAR" }
func (selectStarRule) SubRules() []string        { return []string{"PG.SELECT_STAR.EXPLICIT_COLUMNS"} }
func (selectStarRule) Requirements() Requirement { return RequiresAST }
func (selectStarRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, expression := range ctx.Statement.Projection {
		if expression.Kind != parser.ExpressionStar {
			continue
		}
		issues = append(issues, describeTitled(&analysis.Issue{
			Rule: "PG.SELECT_STAR", Source: analysis.IssueSourceAST, Category: "READABILITY",
			Type: "SELECT_STAR", Severity: analysis.SeverityNotice, Clause: expression.Clause,
			Location: &analysis.Location{
				StartOffset: expression.Location.StartOffset, EndOffset: expression.Location.EndOffset,
				Line: expression.Location.Line, Column: expression.Location.Column,
			},

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.SELECT_STAR.EXPLICIT_COLUMNS", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				selectStarSummaryMessage, nil, selectStarReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, selectStarTitleMessage, selectStarDescriptionMessage, nil))
	}
	return issues
}

type dmlWithoutWhereRule struct{}

func (dmlWithoutWhereRule) Name() string              { return "PG.DML_WITHOUT_WHERE" }
func (dmlWithoutWhereRule) SubRules() []string        { return nil }
func (dmlWithoutWhereRule) Requirements() Requirement { return RequiresAST }
func (dmlWithoutWhereRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	statement := ctx.Statement
	if statement.WherePresent || (statement.Kind != parser.StatementUpdate && statement.Kind != parser.StatementDelete) {
		return nil
	}
	table, schema := "", ""
	if len(statement.Relations) > 0 {
		table = statement.Relations[0].Name.Value
		schema = statement.Relations[0].Schema.Value
	}
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.DML_WITHOUT_WHERE", Source: analysis.IssueSourceAST, Category: "SAFETY",
		Type: "DML_WITHOUT_WHERE", Severity: analysis.SeverityCritical, Clause: "WHERE",
		Schema: schema, Table: table,
		Location: &analysis.Location{
			StartOffset: statement.Location.StartOffset, EndOffset: statement.Location.EndOffset,
			Line: statement.Location.Line, Column: statement.Location.Column,
		},
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.DML_WITHOUT_WHERE.ADD_PREDICATE", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			dmlWithoutWhereSummaryMessage, nil, dmlWithoutWhereReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, dmlWithoutWhereDescriptionMessage, nil)}
}

type sequentialScanRule struct{ minimumRows int64 }

func (sequentialScanRule) Name() string              { return "PG.SEQUENTIAL_SCAN" }
func (sequentialScanRule) SubRules() []string        { return nil }
func (sequentialScanRule) Requirements() Requirement { return RequiresExplain }
func (rule sequentialScanRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Seq Scan" && node.NodeType != "Parallel Seq Scan" {
			return
		}
		scannedRows := node.PlanRows
		tableRows, catalogUsed := catalogRelationRows(ctx, node)
		if scannedRows <= 0 && !catalogUsed || scannedRows < rule.minimumRows && !catalogUsed {
			return
		}
		displayRows := scannedRows
		if tableRows > displayRows {
			displayRows = tableRows
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.SEQUENTIAL_SCAN", Source: planIssueSource(catalogUsed), Category: "PERFORMANCE",
			Type: "SEQUENTIAL_SCAN", Severity: sequentialScanSeverity(ctx, scannedRows, tableRows), Clause: "PLAN",
			Schema: node.Schema, Table: node.Relation, Targets: nativeIssueTarget(node, "PLAN"),
		},
			ctx.Catalog, ctx.Language, sequentialScanDescriptionMessage, map[string]any{
				"Rows": displayRows, "Table": normalizedTable(node),
			}))
	})
	return issues
}

type explicitSortRule struct{ minimumRows int64 }

func (explicitSortRule) Name() string              { return "PG.EXPLICIT_SORT" }
func (explicitSortRule) SubRules() []string        { return nil }
func (explicitSortRule) Requirements() Requirement { return RequiresExplain }
func (rule explicitSortRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if (node.NodeType != "Sort" && node.NodeType != "Incremental Sort") || node.PlanRows < rule.minimumRows {
			return
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.EXPLICIT_SORT", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "EXPLICIT_SORT", Severity: explicitSortSeverity(ctx, node.PlanRows), Clause: "ORDER BY", Targets: nativeIssueTarget(node, "ORDER BY"),
		},
			ctx.Catalog, ctx.Language, explicitSortDescriptionMessage, map[string]any{"Rows": node.PlanRows}))
	})
	return issues
}

type highNestedLoopRule struct{ minimumRows int64 }

func (highNestedLoopRule) Name() string              { return "PG.HIGH_NESTED_LOOP" }
func (highNestedLoopRule) SubRules() []string        { return nil }
func (highNestedLoopRule) Requirements() Requirement { return RequiresExplain }
func (rule highNestedLoopRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Nested Loop" || node.PlanRows < rule.minimumRows {
			return
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.HIGH_NESTED_LOOP", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "HIGH_NESTED_LOOP", Severity: analysis.SeverityWarning, Clause: "JOIN", Targets: nativeIssueTarget(node, "JOIN"),
		},
			ctx.Catalog, ctx.Language, highNestedLoopDescriptionMessage, nil))
	})
	return issues
}

func localize(catalog *sqli18n.Catalog, language string, message *goi18n.Message, data map[string]any) string {
	if language == "" {
		language = "en"
	}
	return sqli18n.LocalizeWithCatalog(catalog, language, message, data)
}
