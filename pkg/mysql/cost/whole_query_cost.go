package cost

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// RecommendationModelVersion identifies recommendation work and access costs.
const RecommendationModelVersion = "whole-query-work-v4"

// wholeQueryWorkScope checks every reachable block before planning a design.
// The two flags avoid normalizing or collecting session settings for unrelated statements.
func wholeQueryWorkScope(query *LogicalQuery) (reason string, normalizeMembership, hasWhereExists bool) {
	seen := make(map[*LogicalQuery]bool)
	var visit func(*LogicalQuery) string
	visit = func(q *LogicalQuery) string {
		if q == nil || seen[q] {
			return ""
		}
		seen[q] = true
		if reason := unsupportedWholeQueryBlock(q); reason != "" {
			return reason
		}
		if q.DML != nil {
			if reason := visit(q.DML.Read); reason != "" {
				return reason
			}
		}
		for _, table := range q.Tables {
			if reason := visit(table.SourceQuery); reason != "" {
				return reason
			}
		}
		if q.SetOp != nil {
			for _, branch := range q.SetOp.Branches {
				if reason := visit(branch); reason != "" {
					return reason
				}
			}
		}
		for _, subquery := range q.Subqueries {
			if subquery == nil {
				continue
			}
			limit := existsMembershipLimit(subquery)
			effect := existsLimitEffect(limit)
			if limit != nil {
				normalizeMembership = true
				if effect == existsLimitEmpty {
					continue // No operator inside the empty input will be executed.
				}
			}
			if subquery.Location == "WHERE" && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) {
				stmt, ok := q.Statement.(*parser.SelectStmt)
				if !ok || !requiredWhereTerm(stmt.Where, subquery.PredicateExpr) {
					return "whole-query work cannot combine an EXISTS result inside this Boolean expression"
				}
				if len(q.Subqueries) > 1 {
					normalizeMembership = true
				}
				if subquery.Query != nil {
					if innerStmt, ok := subquery.Query.Statement.(*parser.SelectStmt); ok {
						if innerStmt.Distinct || innerStmt.OrderBy != nil ||
							(subquery.Query.Root != nil && (subquery.Query.Root.Distinct || subquery.Query.Root.HasOrderBy())) ||
							(effect == existsLimitPreservesFirst && canStripExistsProjection(subquery.Query, innerStmt) &&
								existsHasIgnorableProjectionColumns(subquery.Query, innerStmt)) {
							normalizeMembership = true
						}
					}
				}
				if existsRowsBeforeLimit(subquery.Query) != membershipUnknown {
					normalizeMembership = true
				} else if effect == existsLimitPreservesFirst && (limit == nil || subquery.Correlated) && existsConvertibleBlocks(q, subquery) {
					hasWhereExists = true
				}
			}
			if reason := visit(subquery.Query); reason != "" {
				return reason
			}
		}
		if q.CTE != nil {
			if reason := visit(q.CTE.Definition); reason != "" {
				return reason
			}
		}
		for _, cte := range q.CTEs {
			if reason := visit(cte.Definition); reason != "" {
				return reason
			}
		}
		return ""
	}
	reason = visit(query)
	return reason, normalizeMembership, hasWhereExists
}

func unsupportedWholeQueryBlock(query *LogicalQuery) string {
	if stmt, ok := query.Statement.(*parser.SelectStmt); ok {
		// A set-valued EXISTS has no bound WHERE child in the current virtual
		// table. Planning only the outer block would silently drop its filter.
		for _, predicate := range collectWhereSubqueryPredicates(stmt.Where) {
			exists, ok := predicate.(*parser.ExistsSubqueryExpr)
			if !ok {
				continue
			}
			if input, ok := exists.Sel.(*parser.SubqueryExpr); ok {
				if _, set := input.Query.(*parser.SetOprStmt); set {
					return "whole-query work cannot bind the set operation inside this EXISTS predicate"
				}
			}
		}
		if reason := unsupportedSelectListSubqueryWork(query, stmt); reason != "" {
			return reason
		}
		if stmt.Having != nil {
			return "whole-query work does not yet model HAVING cardinality"
		}
		if stmt.OrderBy != nil {
			for _, item := range stmt.OrderBy.Items {
				if scalarAggregateCount(item.Expr) > 0 {
					return "whole-query work requires aggregate ORDER BY to reference a projected alias"
				}
			}
		}
		if stmt.Fields != nil {
			for _, field := range stmt.Fields.Fields {
				if field == nil {
					continue
				}
				if count := scalarAggregateCount(field.Expr); count > 0 {
					aggregate, ok := field.Expr.(*parser.AggregateFuncExpr)
					if !ok {
						return "whole-query work currently requires direct aggregate projections"
					}
					if aggregate.Distinct {
						return "whole-query work does not yet model DISTINCT aggregate state"
					}
					switch strings.ToLower(aggregate.F) {
					case "count", "sum", "avg", "min", "max":
					default:
						return "whole-query work does not yet model this aggregate function"
					}
				}
			}
		}
	}
	if len(query.Tables) > 1 {
		for _, table := range query.Tables {
			if table.DerivedName != "" {
				return "whole-query work does not yet model repeated derived JOIN materialization"
			}
		}
	}
	return ""
}

func unsupportedSelectListSubqueryWork(query *LogicalQuery, stmt *parser.SelectStmt) string {
	projections, dependent := 0, false
	for _, subquery := range query.Subqueries {
		if subquery.Location != "SELECT" {
			continue
		}
		projections++
		if !subquery.Correlated {
			continue
		}
		dependent = true
		inner := subquery.Query
		if inner == nil || inner.Table == nil || !inner.Table.IsPhysical() || len(inner.Tables) != 1 ||
			inner.Tables[0].Node == nil || len(inner.Subqueries) != 0 ||
			len(subquery.Correlations) == 0 || subquery.HasResidualCorrelation {
			return "whole-query SELECT-list probes require one physical inner table and equality correlation"
		}
		selectStmt, ok := inner.Statement.(*parser.SelectStmt)
		if !ok || selectStmt.GroupBy != nil || inner.Table.Distinct || len(inner.Windows) != 0 || queryCalculatesFoundRows(inner) {
			return "whole-query SELECT-list probes do not yet model grouped, distinct, window or found-rows inner queries"
		}
		if limit := selectStmt.Limit; limit != nil {
			count, countOK := integerExprValue(limit.Count)
			offset, offsetOK := integerExprValue(limit.Offset)
			if !countOK || !offsetOK || count < 0 || offset < 0 {
				return "whole-query SELECT-list probes require a known inner LIMIT and OFFSET"
			}
		}
	}
	if !dependent {
		return ""
	}
	direct := 0
	aliases := make(map[string]bool)
	if stmt.Fields != nil {
		for _, field := range stmt.Fields.Fields {
			if field == nil {
				continue
			}
			expr := field.Expr
			for {
				group, ok := expr.(*parser.ParenthesesExpr)
				if !ok {
					break
				}
				expr = group.Expr
			}
			if _, ok := expr.(*parser.SubqueryExpr); ok {
				direct++
				aliases[field.AsName.L] = field.AsName.L != ""
			}
		}
	}
	if direct != projections {
		return "whole-query SELECT-list probes require direct scalar projections"
	}
	if stmt.Distinct || stmt.GroupBy != nil || len(query.Windows) != 0 || queryAggregateCount(query) != 0 {
		return "whole-query work does not yet model SELECT-list probes with outer grouping, deduplication or windows"
	}
	if stmt.OrderBy != nil {
		for _, item := range stmt.OrderBy.Items {
			column, ok := item.Expr.(*parser.ColumnNameExpr)
			if !ok || (column.Name.Table.L == "" && aliases[column.Name.Name.L]) {
				return "whole-query SELECT-list probes require outer ORDER BY on input columns"
			}
		}
	}
	return ""
}

// RecommendationOptimizeOptions selects the work-accounting objective. The
// default optimizer options retain the historical native-cost calibration.
func RecommendationOptimizeOptions() OptimizeOptions {
	options := DefaultGlobalOptimizeOptions()
	options.WholeQueryCost = true
	return options
}

// scalarAggregateCount stays in the current block and never enters subqueries.
// Explicit traversal avoids Accept's writes to the shared, bound AST.
func scalarAggregateCount(expr parser.ExprNode) int {
	switch e := expr.(type) {
	case *parser.AggregateFuncExpr:
		return 1
	case *parser.BinaryOperationExpr:
		return scalarAggregateCount(e.L) + scalarAggregateCount(e.R)
	case *parser.UnaryOperationExpr:
		return scalarAggregateCount(e.V)
	case *parser.ParenthesesExpr:
		return scalarAggregateCount(e.Expr)
	case *parser.FuncCastExpr:
		return scalarAggregateCount(e.Expr)
	case *parser.FuncCallExpr:
		count := 0
		for _, arg := range e.Args {
			count += scalarAggregateCount(arg)
		}
		return count
	case *parser.CaseExpr:
		count := scalarAggregateCount(e.Value) + scalarAggregateCount(e.ElseClause)
		for _, clause := range e.WhenClauses {
			count += scalarAggregateCount(clause.Expr) + scalarAggregateCount(clause.Result)
		}
		return count
	case *parser.IsNullExpr:
		return scalarAggregateCount(e.Expr)
	case *parser.IsTruthExpr:
		return scalarAggregateCount(e.Expr)
	case *parser.BetweenExpr:
		return scalarAggregateCount(e.Expr) + scalarAggregateCount(e.Left) + scalarAggregateCount(e.Right)
	case *parser.SetCollationExpr:
		return scalarAggregateCount(e.Expr)
	case *parser.PatternInExpr:
		count := scalarAggregateCount(e.Expr)
		for _, item := range e.List {
			count += scalarAggregateCount(item)
		}
		return count
	case *parser.PatternLikeOrIlikeExpr:
		return scalarAggregateCount(e.Expr) + scalarAggregateCount(e.Pattern)
	case *parser.PatternRegexpExpr:
		return scalarAggregateCount(e.Expr) + scalarAggregateCount(e.Pattern)
	case *parser.RowExpr:
		count := 0
		for _, item := range e.Values {
			count += scalarAggregateCount(item)
		}
		return count
	case *parser.WindowFuncExpr:
		count := 0
		for _, arg := range e.Args {
			count += scalarAggregateCount(arg)
		}
		return count
	case *parser.VariableExpr:
		return scalarAggregateCount(e.Value)
	}
	return 0
}

func queryAggregateCount(query *LogicalQuery) int {
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.Fields == nil {
		return 0
	}
	count := 0
	for _, field := range stmt.Fields.Fields {
		if field != nil {
			count += scalarAggregateCount(field.Expr)
		}
	}
	return count
}

func (b *InternalWhatIfBackend) applyWorkAggregation(query *LogicalQuery, root *PlanNode, grouped bool, groupedRows int64) *PlanNode {
	count := queryAggregateCount(query)
	if !grouped && count == 0 {
		return root
	}
	outputRows := groupedRows
	if !grouped {
		outputRows = 1
	}
	if count == 0 {
		count = 1
	}
	inputRows := root.OutputRows
	work := float64(inputRows) * float64(count) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
	root = wrapPlanNode(root, PlanGroup, work, outputRows, true)
	root.CostRows = outputRows
	root.Details = map[string]any{"input_rows": inputRows, "operator_cost": work, "scalar_aggregate": !grouped, "aggregate_count": count,
		"aggregation_unit_cost": float64(count) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost}
	return root
}
