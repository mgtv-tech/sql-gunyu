package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var scalarSubquerySourceGuidanceMessage = &goi18n.Message{ID: "PGScalarSubquerySourceGuidance", Other: "Scalar subquery under review:\n({{.Subquery}})\nOption 1: Inspect EXPLAIN for InitPlan versus repeated SubPlan execution and review indexes on the correlated inputs.\nOption 2: Evaluate a JOIN, LATERAL or grouped alternative only after proving scalar empty-result NULL, multiple-row errors, duplicates and aggregation are preserved. A correlated result cannot be cached once for all outer rows. This is review guidance, not executable replacement SQL."}

func addScalarSourceGuidance(ctx *AnalyzeContext, issue *analysis.Issue, block int, location parser.Location) {
	sql, ok := ctx.Statement.ScalarSubquerySQL(block, location)
	if !ok {
		return
	}
	for _, suggestion := range issue.Suggestions {
		suggestion.Reason, suggestion.ReasonRef = localized(ctx.Catalog, ctx.Language, scalarSubquerySourceGuidanceMessage, map[string]any{"Subquery": sql})
	}
}
