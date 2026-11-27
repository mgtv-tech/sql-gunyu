package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var predicateObservedScanMessage = &goi18n.Message{
	ID:    "PGPredicateObservedScanDescription",
	Other: "The expression{{if .Expression}} {{.Expression}}{{end}} on {{.Column}} cannot directly use the existing ordinary B-tree key{{if .Index}} {{.Index}}{{end}}. The native plan reports a sequential scan of alias {{.Alias}} with {{.Rows}} estimated output rows; this does not prove that an alternative plan is faster.",
}

// coordinateDiagnosticIssues joins positive AST/catalog/native evidence only.
// A flattened predicate list cannot prove Boolean implication. Parsed statements
// use bounded original-AST branches; incomplete legacy evidence remains
// conservative. Native conditions are parsed independently for leaf identity.
func coordinateDiagnosticIssues(ctx *AnalyzeContext, issues []*analysis.Issue) []*analysis.Issue {
	if catalogScopedContextAvailable(ctx) && ctx.Plan != nil && ctx.Plan.Root != nil {
		if clauses := ctx.Statement.PredicateClauses(); len(clauses) > 0 {
			return coordinatePredicateBranches(ctx, issues, clauses)
		}
	}
	if !catalogScopedContextAvailable(ctx) || ctx.Plan == nil || ctx.Plan.Root == nil || len(ctx.Statement.QueryBlocks) != 1 || len(ctx.Bound.Relations) != 1 || len(ctx.Statement.NativeNodeTypes) == 0 {
		return issues
	}
	for _, kind := range ctx.Statement.NativeNodeTypes {
		switch kind {
		case "pg_query.BoolExpr", "pg_query.CaseExpr", "pg_query.SubLink":
			return issues
		}
	}
	var fact *parser.Condition
	for i := range ctx.Statement.Conditions {
		condition := &ctx.Statement.Conditions[i]
		if condition.Clause != "WHERE" {
			continue
		}
		switch condition.Kind {
		case parser.ConditionIndexPredicate, parser.ConditionNullComparison, parser.ConditionNotInSubquery, parser.ConditionScalarSubquery:
			return issues
		case parser.ConditionPredicateExpression:
			if fact != nil {
				return issues
			}
			fact = condition
		}
	}
	if fact == nil {
		return issues
	}
	column, ok := resolveCatalogColumn(ctx, fact.Column)
	if !ok {
		return issues
	}
	leading := false
	for _, index := range column.relation.Indexes {
		if !liveCatalogIndex(index) {
			continue
		}
		// A partial/expression/unknown alternative is not disproved by this model.
		if index.Predicate != "" || index.Expression != "" || len(index.KeyColumns) == 0 {
			return issues
		}
		for _, key := range index.KeyColumns {
			if key == "" {
				return issues
			}
		}
		if ordinaryCatalogBTree(index, column.relation) && index.KeyColumns[0] == column.column.Name {
			leading = true
		}
	}
	if !leading {
		return issues
	}
	var native *explain.PlanNode
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if (node.NodeType == "Seq Scan" || node.NodeType == "Parallel Seq Scan") && node.Path != "" && catalogPlanMatches(ctx, node, column) && nativeExpressionObserved(ctx, node, *fact, column) {
			if native != nil {
				native = &explain.PlanNode{}
				return
			}
			native = node
		}
	})
	if native == nil || native.Path == "" {
		return issues
	}
	causeIndex, scanIndex := -1, -1
	for i, issue := range issues {
		if issue == nil {
			continue
		}
		if issue.Rule == "PG.PREDICATE_EXPRESSION" && issue.Source == analysis.IssueSourceCombined && issue.Location != nil && issue.Location.StartOffset == fact.Location.StartOffset && issue.Location.EndOffset == fact.Location.EndOffset {
			causeIndex = i
		}
		if issue.Rule == "PG.SEQUENTIAL_SCAN" && len(issue.Targets) == 1 && issue.Targets[0].PlanPath == native.Path {
			scanIndex = i
		}
	}
	if causeIndex < 0 || scanIndex < 0 || issues[causeIndex].Severity > analysis.SeverityWarning {
		return issues
	}
	cause := *issues[causeIndex]
	scan := issues[scanIndex]
	cause.Targets = analysisinput.CopyIssueTargets(scan.Targets)
	cause.Targets[0].Clause, cause.Targets[0].Location = cause.Clause, cause.Location
	cause.Evidence = append(append([]analysis.EvidenceRef(nil), cause.Evidence...), scan.Evidence...)
	cause.Suggestions = append(append([]*analysis.Suggestion(nil), cause.Suggestions...), scan.Suggestions...)
	if scan.Severity > cause.Severity {
		cause.Severity = scan.Severity
	}
	alias := native.Alias
	if alias == "" {
		alias = native.Relation
	}
	describe(&cause, ctx.Catalog, ctx.Language, predicateObservedScanMessage, map[string]any{"Column": column.column.Name, "Alias": alias, "Rows": native.PlanRows})
	result := make([]*analysis.Issue, 0, len(issues)-1)
	for i, issue := range issues {
		if i == scanIndex {
			continue
		}
		if i == causeIndex {
			issue = &cause
		}
		result = append(result, issue)
	}
	return result
}

// nativeExpressionObserved compares parser-located function syntax with the
// already parsed native plan's Filter field. It never derives query structure
// from strings, and declines formatting/rewriting that it cannot match exactly.
func nativeExpressionObserved(ctx *AnalyzeContext, node *explain.PlanNode, fact parser.Condition, column catalogColumn) bool {
	if len(node.Conditions) != 1 || node.Conditions[0].Kind != "Filter" {
		return false
	}
	for _, call := range ctx.Statement.FunctionCalls {
		if call.QueryBlockID != fact.QueryBlockID || call.Location.StartOffset > fact.Column.Location.StartOffset {
			continue
		}
		source, ok := ctx.Statement.FunctionCallSQL(call)
		if !ok {
			continue
		}
		start, end := call.Location.StartOffset, call.Location.StartOffset+len(source)
		columnStart, columnEnd := fact.Column.Location.StartOffset, fact.Column.Location.EndOffset
		if columnStart < start || columnEnd > end {
			continue
		}
		prefix, suffix := ctx.Statement.SQL[start:columnStart], ctx.Statement.SQL[columnEnd:end]
		for _, spelling := range catalogColumnSpellings(column, true) {
			if strings.Contains(node.Conditions[0].Expression, prefix+spelling+suffix) {
				return true
			}
		}
	}
	return false
}

func nativeIssueTarget(node *explain.PlanNode, clause string) []analysis.SQLTarget {
	return []analysis.SQLTarget{{PlanPath: node.Path, Alias: node.Alias, Clause: clause, BindingStatus: analysis.BindingUnresolved}}
}
