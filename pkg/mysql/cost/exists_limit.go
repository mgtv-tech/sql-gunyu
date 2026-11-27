package cost

import (
	"fmt"
	"math"
	"math/big"
	"slices"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type membershipRows uint8

const (
	membershipUnknown membershipRows = iota
	membershipEmpty
	membershipOne
	membershipZeroOrOne
)

// prepareExistsLimits interprets LIMIT, constant membership rows, ignorable
// EXISTS modifiers/projections, and idempotent duplicate EXISTS conjuncts. It
// copies only paths to changed blocks; binding and costing share the original AST.
func prepareExistsLimits(query *LogicalQuery) (*LogicalQuery, string) {
	return prepareExistsLimitsWithAncestors(query, nil)
}

func prepareExistsLimitsWithAncestors(query *LogicalQuery, ancestors []*LogicalQuery) (*LogicalQuery, string) {
	prepared := query
	childAncestors := append(ancestors[:len(ancestors):len(ancestors)], query)
	for i, subquery := range query.Subqueries {
		if subquery == nil || subquery.Query == nil {
			continue
		}
		inner, rows, reason := prepareMembershipInput(subquery, childAncestors)
		if reason != "" {
			return nil, reason
		}
		if rows == membershipUnknown && inner == subquery.Query {
			continue
		}
		if prepared == query {
			copy := *query
			copy.Subqueries = slices.Clone(query.Subqueries)
			prepared = &copy
		}
		if rows != membershipUnknown {
			stmt, ok := query.Statement.(*parser.SelectStmt)
			if !ok || !requiredWhereTerm(stmt.Where, subquery.PredicateExpr) {
				return nil, "whole-query work does not model a constant EXISTS inside this Boolean expression"
			}
			if (subquery.Type == SubqueryTypeExists) == (rows == membershipEmpty) {
				prepared.emptyExistsFilter = true
			} else if subquery.PredicateExpr != nil {
				redundant := make(map[parser.ExprNode]bool, len(prepared.redundantExistsExprs)+1)
				for expr := range prepared.redundantExistsExprs {
					redundant[expr] = true
				}
				redundant[subquery.PredicateExpr] = true
				prepared.redundantExistsExprs = redundant
			}
			// A proven constant term needs no probe.
			prepared.Subqueries[i] = nil
			continue
		}
		copy := *subquery
		copy.Query = inner
		prepared.Subqueries[i] = &copy
	}
	if prepared != query {
		prepared.Subqueries = slices.DeleteFunc(prepared.Subqueries, func(s *LogicalSubquery) bool { return s == nil })
	}
	prepared = deduplicateIdempotentExists(prepared, ancestors, prepared != query)
	return prepared, ""
}

func prepareMembershipInput(subquery *LogicalSubquery, ancestors []*LogicalQuery) (*LogicalQuery, membershipRows, string) {
	limit := existsMembershipLimit(subquery)
	effect := existsLimitEffect(limit)
	if effect == existsLimitEmpty {
		return subquery.Query, membershipEmpty, ""
	}
	inner, reason := prepareExistsLimitsWithAncestors(subquery.Query, ancestors)
	if reason != "" {
		return nil, membershipUnknown, reason
	}
	isWhereExists := subquery.Location == "WHERE" && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists)
	if isWhereExists {
		rows := existsRowsBeforeLimit(inner)
		if rows == membershipEmpty || (inner.emptyExistsFilter && rows != membershipOne) {
			return inner, membershipEmpty, ""
		}
		switch effect {
		case existsLimitUnknown:
			return nil, membershipUnknown, "whole-query EXISTS requires bound LIMIT and OFFSET values for its input binding"
		case existsLimitSkipsFirst:
			if rows == membershipOne || rows == membershipZeroOrOne {
				return inner, membershipEmpty, ""
			}
			return nil, membershipUnknown, "whole-query EXISTS requires the post-OFFSET witness count for its input binding"
		}
		if rows == membershipOne {
			return inner, membershipOne, ""
		}
		if rows == membershipZeroOrOne {
			return nil, membershipUnknown, "whole-query EXISTS cannot evaluate this tableless WHERE predicate"
		}
	}
	stripLimit := limit != nil && subquery.Correlated
	stripModifiers := false
	normalizeProjection := false
	if isWhereExists && effect == existsLimitPreservesFirst {
		if stmt, ok := inner.Statement.(*parser.SelectStmt); ok {
			if stmt.Distinct || stmt.OrderBy != nil ||
				(inner.Root != nil && (inner.Root.Distinct || inner.Root.HasOrderBy())) ||
				(inner.Table != nil && (inner.Table.Distinct || inner.Table.HasOrderBy())) {
				stripModifiers = true
			}
			if canStripExistsProjection(inner, stmt) && existsHasIgnorableProjectionColumns(inner, stmt) {
				normalizeProjection = true
			}
		}
	}
	if !stripLimit && !stripModifiers && !normalizeProjection {
		return inner, membershipUnknown, ""
	}
	// A positive count at offset zero preserves the first witness of every
	// binding. Without a positive OFFSET, DISTINCT, ORDER BY, and unreferenced
	// SELECT columns inside EXISTS do not change membership emptiness.
	copy := *inner
	if stripLimit {
		copy.existsLimitRemoved = true
	}
	if stripModifiers || normalizeProjection {
		copy.existsModifiersRemoved = true
		normalizeExistsQueryNodes(&copy, inner, stripModifiers, normalizeProjection)
	}
	switch stmt := inner.Statement.(type) {
	case *parser.SelectStmt:
		s := *stmt
		if stripLimit {
			s.Limit = nil
		}
		if stripModifiers {
			s.Distinct = false
			s.OrderBy = nil
		}
		copy.Statement = &s
	case *parser.SetOprStmt:
		s := *stmt
		if stripLimit {
			s.Limit = nil
		}
		copy.Statement = &s
	}
	return &copy, membershipUnknown, ""
}

type membershipLimitEffect uint8

const (
	existsLimitUnknown membershipLimitEffect = iota
	existsLimitEmpty
	existsLimitPreservesFirst
	existsLimitSkipsFirst
)

// EXISTS distinguishes zero and positive values over MySQL's unsigned LIMIT range.
func existsLimitEffect(limit *parser.Limit) membershipLimitEffect {
	if limit == nil {
		return existsLimitPreservesFirst
	}
	positive := func(expr parser.ExprNode) (bool, bool) {
		if expr == nil || expr.GetFlag()&parser.FlagHasParamMarker != 0 {
			return false, false
		}
		if v, ok := parser.ExtractValueFromExpr(expr).(uint64); ok {
			return v > 0, true
		}
		v, ok := integerExprValue(expr)
		return v > 0, ok && v >= 0
	}
	count, known := positive(limit.Count)
	if !known {
		return existsLimitUnknown
	}
	if !count {
		return existsLimitEmpty
	}
	if limit.Offset != nil {
		offset, known := positive(limit.Offset)
		if !known {
			return existsLimitUnknown
		}
		if offset {
			return existsLimitSkipsFirst
		}
	}
	return existsLimitPreservesFirst
}

func existsMembershipLimit(subquery *LogicalSubquery) *parser.Limit {
	if subquery.Query != nil && subquery.Location == "WHERE" &&
		(subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) {
		return logicalQueryLimit(subquery.Query.Statement)
	}
	return nil
}

// Only WHERE's mandatory conjuncts can prove the complete input empty.
func requiredWhereTerm(where, term parser.ExprNode) bool {
	if term == nil {
		return false
	}
	if where == term {
		return true
	}
	switch e := where.(type) {
	case *parser.ParenthesesExpr:
		return requiredWhereTerm(e.Expr, term)
	case *parser.BinaryOperationExpr:
		return e.Op == parser.OpLogicAnd && (requiredWhereTerm(e.L, term) || requiredWhereTerm(e.R, term))
	}
	return false
}

// A scalar aggregate emits one row even on empty input. A SELECT with no
// FROM starts with one row, which its WHERE may reject. Windows preserve it.
func existsRowsBeforeLimit(q *LogicalQuery) membershipRows {
	if q == nil || q.SetOp != nil {
		return membershipUnknown
	}
	stmt, ok := q.Statement.(*parser.SelectStmt)
	if !ok || stmt.Kind != parser.SelectStmtKindSelect || stmt.GroupBy != nil || stmt.Having != nil {
		return membershipUnknown
	}
	if queryAggregateCount(q) > 0 {
		return membershipOne
	}
	if stmt.From != nil {
		return membershipUnknown
	}
	if stmt.Where == nil {
		return membershipOne
	}
	switch evalConstantWhereTruth(stmt.Where) {
	case constantTruthTrue:
		return membershipOne
	case constantTruthFalse, constantTruthNull:
		return membershipEmpty
	default:
		return membershipZeroOrOne
	}
}

type constantTruth uint8

const (
	constantTruthUnknown constantTruth = iota
	constantTruthTrue
	constantTruthFalse
	constantTruthNull
)

func boolToConstantTruth(b bool) constantTruth {
	if b {
		return constantTruthTrue
	}
	return constantTruthFalse
}

// evalConstantWhereTruth folds pure SQL three-valued constant expressions
// without consulting columns, functions, parameters, or collation-dependent
// string comparisons. Anything outside that provable subset returns
// constantTruthUnknown so callers keep their conservative fallback.
func evalConstantWhereTruth(expr parser.ExprNode) constantTruth {
	switch e := expr.(type) {
	case nil:
		return constantTruthUnknown
	case *parser.ParenthesesExpr:
		return evalConstantWhereTruth(e.Expr)
	case *parser.ValueExpr:
		if e.GetFlag()&parser.FlagHasParamMarker != 0 {
			return constantTruthUnknown
		}
		if e.Datum.IsNull() {
			return constantTruthNull
		}
		if num, ok := evalConstantNumber(e); ok {
			return boolToConstantTruth(num.Sign() != 0)
		}
		return constantTruthUnknown
	case *parser.UnaryOperationExpr:
		switch e.Op {
		case parser.OpNot, parser.OpNot2:
			switch evalConstantWhereTruth(e.V) {
			case constantTruthTrue:
				return constantTruthFalse
			case constantTruthFalse:
				return constantTruthTrue
			case constantTruthNull:
				return constantTruthNull
			default:
				return constantTruthUnknown
			}
		case parser.OpPlus, parser.OpMinus:
			if isConstantNull(e.V) {
				return constantTruthNull
			}
			if num, ok := evalConstantNumber(e); ok {
				return boolToConstantTruth(num.Sign() != 0)
			}
			return constantTruthUnknown
		default:
			return constantTruthUnknown
		}
	case *parser.IsNullExpr:
		if isConstantNull(e.Expr) {
			return boolToConstantTruth(!e.Not)
		}
		if isProvenNonNullConstant(e.Expr) {
			return boolToConstantTruth(e.Not)
		}
		return constantTruthUnknown
	case *parser.IsTruthExpr:
		v := evalConstantWhereTruth(e.Expr)
		if v == constantTruthUnknown {
			return constantTruthUnknown
		}
		var matches bool
		if e.True != 0 {
			matches = v == constantTruthTrue
		} else {
			matches = v == constantTruthFalse
		}
		if e.Not {
			matches = !matches
		}
		return boolToConstantTruth(matches)
	case *parser.BinaryOperationExpr:
		switch e.Op {
		case parser.OpLogicAnd:
			l := evalConstantWhereTruth(e.L)
			r := evalConstantWhereTruth(e.R)
			if l == constantTruthUnknown || r == constantTruthUnknown {
				return constantTruthUnknown
			}
			if l == constantTruthFalse || r == constantTruthFalse {
				return constantTruthFalse
			}
			if l == constantTruthTrue && r == constantTruthTrue {
				return constantTruthTrue
			}
			return constantTruthNull
		case parser.OpLogicOr:
			l := evalConstantWhereTruth(e.L)
			r := evalConstantWhereTruth(e.R)
			if l == constantTruthUnknown || r == constantTruthUnknown {
				return constantTruthUnknown
			}
			if l == constantTruthTrue || r == constantTruthTrue {
				return constantTruthTrue
			}
			if l == constantTruthFalse && r == constantTruthFalse {
				return constantTruthFalse
			}
			return constantTruthNull
		case parser.OpLogicXor:
			l := evalConstantWhereTruth(e.L)
			r := evalConstantWhereTruth(e.R)
			if l == constantTruthUnknown || r == constantTruthUnknown {
				return constantTruthUnknown
			}
			if l == constantTruthNull || r == constantTruthNull {
				return constantTruthNull
			}
			return boolToConstantTruth(l != r)
		case parser.OpEQ, parser.OpNE, parser.OpNullEQ, parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
			return evalConstantComparison(e.Op, e.L, e.R)
		default:
			return constantTruthUnknown
		}
	default:
		return constantTruthUnknown
	}
}

func evalConstantComparison(op parser.Op, left, right parser.ExprNode) constantTruth {
	lNull := isConstantNull(left)
	rNull := isConstantNull(right)
	if lNull || rNull {
		if op == parser.OpNullEQ {
			if lNull && rNull {
				return constantTruthTrue
			}
			if (lNull && isProvenNonNullConstant(right)) || (rNull && isProvenNonNullConstant(left)) {
				return constantTruthFalse
			}
			return constantTruthUnknown
		}
		if (lNull && (rNull || isProvenNonNullConstant(right))) || (rNull && isProvenNonNullConstant(left)) {
			return constantTruthNull
		}
		return constantTruthUnknown
	}
	lNum, lOK := evalConstantNumber(left)
	rNum, rOK := evalConstantNumber(right)
	if !lOK || !rOK {
		return constantTruthUnknown
	}
	cmp := lNum.Cmp(rNum)
	switch op {
	case parser.OpEQ, parser.OpNullEQ:
		return boolToConstantTruth(cmp == 0)
	case parser.OpNE:
		return boolToConstantTruth(cmp != 0)
	case parser.OpLT:
		return boolToConstantTruth(cmp < 0)
	case parser.OpLE:
		return boolToConstantTruth(cmp <= 0)
	case parser.OpGT:
		return boolToConstantTruth(cmp > 0)
	case parser.OpGE:
		return boolToConstantTruth(cmp >= 0)
	default:
		return constantTruthUnknown
	}
}

func isConstantNull(expr parser.ExprNode) bool {
	return parser.IsNullValue(expr)
}

func isProvenNonNullConstant(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return isProvenNonNullConstant(e.Expr)
	case *parser.ValueExpr:
		return e.GetFlag()&parser.FlagHasParamMarker == 0 && !e.Datum.IsNull()
	case *parser.UnaryOperationExpr:
		if e.Op == parser.OpPlus || e.Op == parser.OpMinus {
			_, ok := evalConstantNumber(e)
			return ok
		}
		v := evalConstantWhereTruth(e)
		return v == constantTruthTrue || v == constantTruthFalse
	default:
		v := evalConstantWhereTruth(e)
		return v == constantTruthTrue || v == constantTruthFalse
	}
}

func evalConstantNumber(expr parser.ExprNode) (*big.Rat, bool) {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return evalConstantNumber(e.Expr)
	case *parser.UnaryOperationExpr:
		switch e.Op {
		case parser.OpPlus:
			return evalConstantNumber(e.V)
		case parser.OpMinus:
			v, ok := evalConstantNumber(e.V)
			if !ok {
				return nil, false
			}
			return new(big.Rat).Neg(v), true
		default:
			return nil, false
		}
	case *parser.ValueExpr:
		if e.GetFlag()&parser.FlagHasParamMarker != 0 || e.Datum.IsNull() {
			return nil, false
		}
		switch v := e.Datum.GetValue().(type) {
		case int64:
			return new(big.Rat).SetInt64(v), true
		case uint64:
			return new(big.Rat).SetInt(new(big.Int).SetUint64(v)), true
		case float32:
			f := float64(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, false
			}
			return new(big.Rat).SetFloat64(f), true
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, false
			}
			return new(big.Rat).SetFloat64(v), true
		default:
			if e.Datum.Kind() == parser.KindMysqlDecimal ||
				(e.Datum.Kind() == parser.KindInterface && e.GetType() != nil && e.GetType().Tp == parser.TypeNewDecimal) {
				if s, ok := v.(fmt.Stringer); ok {
					rat, ok := new(big.Rat).SetString(s.String())
					return rat, ok
				}
			}
			return nil, false
		}
	default:
		return nil, false
	}
}
