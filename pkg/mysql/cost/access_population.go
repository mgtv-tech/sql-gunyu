package cost

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type accessPredicates struct {
	expr           parser.ExprNode
	dnf            *explain.DNFResult
	deferred       bool
	fullPopulation bool
}

// scopeAccessPredicates projects the query block's WHERE predicates onto the
// inputs available to an unparameterized, standalone table scan.
//
// Why it is needed:
// In correlated subqueries or join contexts, predicates attached to a table often
// reference external relations (e.g., d.city = p.id) or subqueries. When evaluating
// the table as an independent standalone scan, external values are not yet bound,
// meaning these predicates cannot provide local filtering or standalone index ref/range
// access. Such predicates must be deferred to the outer operator (e.g., nested-loop probe).
//
// Logic:
//  1. Defers subquery comparisons and external column bindings from the table's DNF.
//  2. Handles DNF relaxation: removing a deferred predicate from a DNF conjunct relaxes
//     that OR branch. If an arm loses all local restrictions, the entire disjunction
//     evaluates to TRUE, meaning the WHERE clause provides no local row filtering.
//  3. Fallback to full population: if local predicates cannot be safely reconstructed
//     (e.g., DNF overflow with external bindings or zero local restrictions), the scan
//     conservatively falls back to the full table population to avoid underestimating cost.
//  4. Suppresses the un-scoped raw AST expression when conditions are deferred, ensuring
//     callers rely strictly on the scoped DNF.
func scopeAccessPredicates(table *explain.VirtualTable, wholeQuery bool) accessPredicates {
	expr := table.GetWhereExpr()
	scan := table.GetTable()

	// 1. Strip predicates that cannot be evaluated during a standalone scan:
	// - Subquery comparisons (e.g., WHERE col = (SELECT ...))
	// - External column bindings (e.g., correlated references like d.city = p.id in whole-query mode)
	dnf, deferred := accessPathDNFWithoutDeferredPredicates(table.GetWhereDNF(), func(term parser.ExprNode) bool {
		return expressionContainsSubqueryComparison(term) ||
			wholeQuery && scanPredicateHasExternalBinding(term, scan)
	})

	// 2. Check for DNF relaxation: if stripping deferred terms leaves any OR arm
	// with no remaining restrictions, that arm evaluates to TRUE for this input.
	// In a disjunction (A OR B), TRUE OR ... is TRUE, meaning the WHERE clause
	// performs no local row filtering at the standalone scan stage.
	if wholeQuery && deferred && dnf != nil && !dnf.Overflow && !dnfFiltersRows(dnf) {
		// An OR arm with no restriction is TRUE for this input.
		dnf = nil
	}

	// 3. Fallback to full table population:
	// When DNF has no filtering capacity (dnf == nil) or DNF expansion exceeded
	// enumeration limits (Overflow), and there were deferred/external bindings,
	// the local predicate cannot be safely reconstructed. We must conservatively
	// assume the scan reads the full table population to avoid underestimating work.
	fullPopulation := wholeQuery && (dnf == nil || dnf.Overflow) &&
		(deferred || scanPredicateHasExternalBinding(expr, scan))

	// 4. Suppress the un-scoped raw expression if conditions were deferred or
	// fell back to full population, preventing callers from accidentally using
	// predicates with unbound external references.
	if deferred || fullPopulation {
		expr = nil
	}
	return accessPredicates{expr: expr, dnf: dnf, deferred: deferred, fullPopulation: fullPopulation}
}

func (p accessPredicates) workRows(info *db.TableInfo) (rows int64, impossible bool) {
	return p.workRowsWithCache(info, nil)
}

func (p accessPredicates) workRowsWithCache(info *db.TableInfo, cache *db.SampleMatchCache) (rows int64, impossible bool) {
	if p.fullPopulation {
		return info.GetTableRows(), false
	}
	if workFilterImpossible(p.dnf) {
		return 0, true
	}
	return workLogicalRowsWithCache(p.expr, p.dnf, info, cache), false
}

// scanPredicateHasExternalBinding checks the operands of predicates supported
// by the scan estimator. The relation occurrence must match, even for two
// aliases of the same physical table. Nested subqueries have their own scope.
func scanPredicateHasExternalBinding(expr parser.ExprNode, scan *parser.TableName) bool {
	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		if e.Name == nil || e.Name.CachedTableRef == nil || e.Name.CachedTableRef.Source == scan {
			return false
		}
		// A pushed comparison may refer to a derived column that the binder
		// already mapped to this exact base occurrence.
		source := e.Name.RealItem().CachedTableRef
		return source == nil || source.Source != scan
	case *parser.BinaryOperationExpr:
		return scanPredicateHasExternalBinding(e.L, scan) || scanPredicateHasExternalBinding(e.R, scan)
	case *parser.UnaryOperationExpr:
		return scanPredicateHasExternalBinding(e.V, scan)
	case *parser.ParenthesesExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan)
	case *parser.PatternInExpr:
		if scanPredicateHasExternalBinding(e.Expr, scan) {
			return true
		}
		for _, item := range e.List {
			if scanPredicateHasExternalBinding(item, scan) {
				return true
			}
		}
	case *parser.BetweenExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan) ||
			scanPredicateHasExternalBinding(e.Left, scan) || scanPredicateHasExternalBinding(e.Right, scan)
	case *parser.PatternLikeOrIlikeExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan) || scanPredicateHasExternalBinding(e.Pattern, scan)
	case *parser.IsNullExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan)
	case *parser.IsTruthExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan)
	case *parser.PatternRegexpExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan) || scanPredicateHasExternalBinding(e.Pattern, scan)
	case *parser.SetCollationExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan)
	case *parser.FuncCallExpr:
		for _, arg := range e.Args {
			if scanPredicateHasExternalBinding(arg, scan) {
				return true
			}
		}
	case *parser.FuncCastExpr:
		return scanPredicateHasExternalBinding(e.Expr, scan)
	case *parser.CaseExpr:
		if scanPredicateHasExternalBinding(e.Value, scan) || scanPredicateHasExternalBinding(e.ElseClause, scan) {
			return true
		}
		for _, when := range e.WhenClauses {
			if scanPredicateHasExternalBinding(when.Expr, scan) || scanPredicateHasExternalBinding(when.Result, scan) {
				return true
			}
		}
	case *parser.RowExpr:
		for _, item := range e.Values {
			if scanPredicateHasExternalBinding(item, scan) {
				return true
			}
		}
	}
	return false
}

// queryBlockHasExternalBinding reports whether any predicate owned directly by
// query (WHERE or JOIN ON, excluding nested subqueries) references a column
// bound to a relation occurrence outside query's own FROM tables.
func queryBlockHasExternalBinding(query *LogicalQuery) bool {
	if query == nil || len(query.Tables) == 0 {
		return false
	}
	localRefs := make(map[*parser.TableSource]bool, len(query.Tables))
	localSources := make(map[parser.ResultSetNode]bool, len(query.Tables))
	localNames := make(map[string]bool, len(query.Tables))
	canon := func(name string) string {
		if query.Root != nil {
			return query.Root.Canonicalizer().Identifier(name)
		}
		return name
	}
	for _, table := range query.Tables {
		if table == nil {
			continue
		}
		if table.Alias != "" {
			localNames[canon(table.Alias)] = true
		} else if table.RealName != "" {
			localNames[canon(table.RealName)] = true
		}
		if table.Node != nil {
			if tn := table.Node.GetTable(); tn != nil {
				localSources[tn] = true
			}
		}
	}
	var selectStmt *parser.SelectStmt
	if stmt, ok := query.Statement.(*parser.SelectStmt); ok {
		selectStmt = stmt
		if stmt.From != nil && stmt.From.TableRefs != nil {
			var sources []*parser.TableSource
			collectOuterTableSources(stmt.From.TableRefs, &sources)
			for _, src := range sources {
				if src == nil {
					continue
				}
				localRefs[src] = true
				if src.Source != nil {
					localSources[src.Source] = true
				}
				if alias := src.Alias().O; alias != "" {
					localNames[canon(alias)] = true
				}
			}
		}
	}
	if selectStmt != nil {
		if exprHasExternalBinding(selectStmt.Where, localRefs, localSources, localNames, canon) {
			return true
		}
		if selectStmt.From != nil && joinRefsHaveExternalBinding(selectStmt.From.TableRefs, localRefs, localSources, localNames, canon) {
			return true
		}
	}
	if query.Root != nil && exprHasExternalBinding(query.Root.GetWhereExpr(), localRefs, localSources, localNames, canon) {
		return true
	}
	for _, table := range query.Tables {
		if table != nil && table.Node != nil && exprHasExternalBinding(table.Node.GetWhereExpr(), localRefs, localSources, localNames, canon) {
			return true
		}
	}
	return false
}

func joinRefsHaveExternalBinding(node parser.ResultSetNode, localRefs map[*parser.TableSource]bool,
	localSources map[parser.ResultSetNode]bool, localNames map[string]bool, canon func(string) string) bool {
	join, ok := node.(*parser.Join)
	if !ok || join == nil {
		if src, ok := node.(*parser.TableSource); ok && src != nil && !src.IsDerivedTable {
			return joinRefsHaveExternalBinding(src.Source, localRefs, localSources, localNames, canon)
		}
		return false
	}
	if join.On != nil && exprHasExternalBinding(join.On.Expr, localRefs, localSources, localNames, canon) {
		return true
	}
	return joinRefsHaveExternalBinding(join.Left, localRefs, localSources, localNames, canon) ||
		joinRefsHaveExternalBinding(join.Right, localRefs, localSources, localNames, canon)
}

func exprHasExternalBinding(expr parser.ExprNode, localRefs map[*parser.TableSource]bool,
	localSources map[parser.ResultSetNode]bool, localNames map[string]bool, canon func(string) string) bool {
	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		if e.Name == nil {
			return false
		}
		if e.Name.CachedTableRef != nil {
			if localRefs[e.Name.CachedTableRef] || localSources[e.Name.CachedTableRef.Source] {
				return false
			}
			source := e.Name.RealItem().CachedTableRef
			return source == nil || (!localRefs[source] && !localSources[source.Source])
		}
		if e.Name.Table.O != "" && len(localNames) > 0 {
			return !localNames[canon(e.Name.Table.O)]
		}
		return false
	case *parser.BinaryOperationExpr:
		return exprHasExternalBinding(e.L, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.R, localRefs, localSources, localNames, canon)
	case *parser.UnaryOperationExpr:
		return exprHasExternalBinding(e.V, localRefs, localSources, localNames, canon)
	case *parser.ParenthesesExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon)
	case *parser.PatternInExpr:
		if exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon) {
			return true
		}
		for _, item := range e.List {
			if exprHasExternalBinding(item, localRefs, localSources, localNames, canon) {
				return true
			}
		}
	case *parser.BetweenExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.Left, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.Right, localRefs, localSources, localNames, canon)
	case *parser.PatternLikeOrIlikeExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.Pattern, localRefs, localSources, localNames, canon)
	case *parser.IsNullExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon)
	case *parser.IsTruthExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon)
	case *parser.PatternRegexpExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.Pattern, localRefs, localSources, localNames, canon)
	case *parser.SetCollationExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon)
	case *parser.FuncCallExpr:
		for _, arg := range e.Args {
			if exprHasExternalBinding(arg, localRefs, localSources, localNames, canon) {
				return true
			}
		}
	case *parser.FuncCastExpr:
		return exprHasExternalBinding(e.Expr, localRefs, localSources, localNames, canon)
	case *parser.CaseExpr:
		if exprHasExternalBinding(e.Value, localRefs, localSources, localNames, canon) ||
			exprHasExternalBinding(e.ElseClause, localRefs, localSources, localNames, canon) {
			return true
		}
		for _, when := range e.WhenClauses {
			if exprHasExternalBinding(when.Expr, localRefs, localSources, localNames, canon) ||
				exprHasExternalBinding(when.Result, localRefs, localSources, localNames, canon) {
				return true
			}
		}
	case *parser.RowExpr:
		for _, item := range e.Values {
			if exprHasExternalBinding(item, localRefs, localSources, localNames, canon) {
				return true
			}
		}
	}
	return false
}
