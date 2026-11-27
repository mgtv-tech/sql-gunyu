package cost

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func deduplicateIdempotentExists(query *LogicalQuery, ancestors []*LogicalQuery, alreadyCopied bool) *LogicalQuery {
	if query == nil || len(query.Subqueries) < 2 {
		return query
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.Where == nil {
		return query
	}
	subAncestors := append(ancestors[:len(ancestors):len(ancestors)], query)
	seen := make(map[string]bool, len(query.Subqueries))
	var keep []*LogicalSubquery
	var redundant map[parser.ExprNode]bool
	for _, sub := range query.Subqueries {
		key := canonicalExistsConjunctKey(query, stmt.Where, sub, subAncestors)
		if key != "" && seen[key] {
			if redundant == nil {
				redundant = make(map[parser.ExprNode]bool)
				for expr := range query.redundantExistsExprs {
					redundant[expr] = true
				}
			}
			redundant[sub.PredicateExpr] = true
			continue
		}
		if key != "" {
			seen[key] = true
		}
		keep = append(keep, sub)
	}
	if len(redundant) == 0 {
		return query
	}
	prepared := query
	if !alreadyCopied {
		copy := *query
		prepared = &copy
	}
	prepared.Subqueries = keep
	prepared.redundantExistsExprs = redundant
	return prepared
}

type existsDedupContext struct {
	inner         *LogicalQuery
	innerWhere    parser.ExprNode
	ancestors     []*LogicalQuery
	innerCanon    relation.Canonicalizer
	orderedTables []*LogicalTable
	localIndex    map[*LogicalTable]int
	ignoredExprs  map[parser.ExprNode]bool
	childByExpr   map[parser.ExprNode]*LogicalSubquery
}

func canonicalExistsConjunctKey(parent *LogicalQuery, parentWhere parser.ExprNode, sub *LogicalSubquery, ancestors []*LogicalQuery) string {
	if parent == nil || sub == nil || sub.Query == nil || sub.Location != "WHERE" {
		return ""
	}
	var polarity string
	switch sub.Type {
	case SubqueryTypeExists:
		polarity = "exists"
	case SubqueryTypeNotExists:
		polarity = "not_exists"
	default:
		return ""
	}
	if !requiredWhereTerm(parentWhere, sub.PredicateExpr) {
		return ""
	}
	inner := sub.Query
	stmt, ok := inner.Statement.(*parser.SelectStmt)
	if !ok || stmt.Kind != parser.SelectStmtKindSelect ||
		inner.SetOp != nil || inner.CTE != nil || len(inner.CTEs) > 0 || len(inner.Windows) > 0 ||
		stmt.LockInfo != nil || stmt.With != nil || stmt.Having != nil ||
		queryAggregateCount(inner) > 0 {
		return ""
	}
	if existsLimitEffect(stmt.Limit) != existsLimitPreservesFirst {
		return ""
	}
	if !isIgnorableExistsSelectList(inner, stmt) {
		return ""
	}
	if stmt.OrderBy != nil {
		for _, item := range stmt.OrderBy.Items {
			if item == nil || !isPureExistsSelectExpr(item.Expr) {
				return ""
			}
		}
	}
	ctx, fromKey, innerJoinConds, ok := buildExistsDedupContext(inner, stmt, ancestors)
	if !ok {
		return ""
	}
	var conjunctKeys []string
	conjunctSeen := make(map[string]bool)
	addConjunctExpr := func(expr parser.ExprNode) bool {
		return collectCanonicalAndConjuncts(expr, ctx, conjunctSeen, &conjunctKeys)
	}
	for _, cond := range innerJoinConds {
		if !addConjunctExpr(cond) {
			return ""
		}
	}
	if stmt.Where != nil {
		if !addConjunctExpr(stmt.Where) {
			return ""
		}
	}
	sort.Strings(conjunctKeys)

	var groupKeys []string
	if stmt.GroupBy != nil {
		groupSeen := make(map[string]bool, len(stmt.GroupBy.Items))
		for _, item := range stmt.GroupBy.Items {
			if item == nil {
				return ""
			}
			gk := canonicalExprKey(item.Expr, ctx)
			if gk == "" {
				return ""
			}
			if !groupSeen[gk] {
				groupSeen[gk] = true
				groupKeys = append(groupKeys, gk)
			}
		}
		sort.Strings(groupKeys)
	}

	return encodeLengthPrefixedParts(
		polarity,
		fromKey,
		encodeLengthPrefixedParts(conjunctKeys...),
		encodeLengthPrefixedParts(groupKeys...),
	)
}

func isIgnorableExistsSelectList(inner *LogicalQuery, stmt *parser.SelectStmt) bool {
	if inner == nil || stmt == nil || stmt.Fields == nil || len(stmt.Fields.Fields) == 0 {
		return false
	}
	for _, sub := range inner.Subqueries {
		if sub != nil && sub.Location == "SELECT" {
			return false
		}
	}
	for _, field := range stmt.Fields.Fields {
		if field == nil {
			return false
		}
		if field.WildCard != nil {
			continue
		}
		if !isPureExistsSelectExpr(field.Expr) {
			return false
		}
	}
	return true
}

func isPureExistsSelectExpr(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case nil:
		return false
	case *parser.ValueExpr:
		return e.GetFlag()&parser.FlagHasParamMarker == 0
	case *parser.ColumnNameExpr:
		return e.Name != nil
	case *parser.ParenthesesExpr:
		return isPureExistsSelectExpr(e.Expr)
	case *parser.UnaryOperationExpr:
		return isPureExistsSelectExpr(e.V)
	case *parser.BinaryOperationExpr:
		return isPureExistsSelectExpr(e.L) && isPureExistsSelectExpr(e.R)
	case *parser.IsNullExpr:
		return isPureExistsSelectExpr(e.Expr)
	case *parser.IsTruthExpr:
		return isPureExistsSelectExpr(e.Expr)
	case *parser.BetweenExpr:
		return isPureExistsSelectExpr(e.Expr) && isPureExistsSelectExpr(e.Left) && isPureExistsSelectExpr(e.Right)
	case *parser.PatternInExpr:
		if e.Sel != nil || !isPureExistsSelectExpr(e.Expr) {
			return false
		}
		for _, item := range e.List {
			if !isPureExistsSelectExpr(item) {
				return false
			}
		}
		return true
	case *parser.PatternLikeOrIlikeExpr:
		return isPureExistsSelectExpr(e.Expr) && isPureExistsSelectExpr(e.Pattern)
	case *parser.PatternRegexpExpr:
		return isPureExistsSelectExpr(e.Expr) && isPureExistsSelectExpr(e.Pattern)
	case *parser.CaseExpr:
		if e.Value != nil && !isPureExistsSelectExpr(e.Value) {
			return false
		}
		if e.ElseClause != nil && !isPureExistsSelectExpr(e.ElseClause) {
			return false
		}
		for _, wc := range e.WhenClauses {
			if wc == nil || !isPureExistsSelectExpr(wc.Expr) || !isPureExistsSelectExpr(wc.Result) {
				return false
			}
		}
		return true
	case *parser.RowExpr:
		for _, v := range e.Values {
			if !isPureExistsSelectExpr(v) {
				return false
			}
		}
		return true
	case *parser.FuncCastExpr:
		return isPureExistsSelectExpr(e.Expr)
	case *parser.SetCollationExpr:
		return isPureExistsSelectExpr(e.Expr)
	default:
		return false
	}
}

func buildExistsDedupContext(inner *LogicalQuery, stmt *parser.SelectStmt, ancestors []*LogicalQuery) (*existsDedupContext, string, []parser.ExprNode, bool) {
	if len(inner.Tables) == 0 || stmt.From == nil || stmt.From.TableRefs == nil {
		return nil, "", nil, false
	}
	innerCanon, ok := parentCanonicalizer(inner)
	if !ok {
		return nil, "", nil, false
	}
	for _, tbl := range inner.Tables {
		if tbl == nil || tbl.Node == nil || !tbl.Node.IsPhysical() || tbl.DerivedName != "" || tbl.CTEName != "" {
			return nil, "", nil, false
		}
	}

	hasOuterJoin := inner.OuterJoin != nil || inner.JoinTree != nil || joinTreeHasOuterJoin(stmt.From.TableRefs)
	orderedTables := slices.Clone(inner.Tables)
	if !hasOuterJoin && len(orderedTables) > 1 && allDistinctRelations(orderedTables) {
		sort.Slice(orderedTables, func(i, j int) bool {
			ri, rj := logicalRelationKey(orderedTables[i]), logicalRelationKey(orderedTables[j])
			if ri.Database != rj.Database {
				return ri.Database < rj.Database
			}
			return ri.Table < rj.Table
		})
	}
	localIndex := make(map[*LogicalTable]int, len(orderedTables))
	for i, tbl := range orderedTables {
		localIndex[tbl] = i
	}
	childByExpr := make(map[parser.ExprNode]*LogicalSubquery, len(inner.Subqueries))
	for _, child := range inner.Subqueries {
		if child != nil && child.PredicateExpr != nil {
			childByExpr[child.PredicateExpr] = child
		}
	}
	ctx := &existsDedupContext{
		inner:         inner,
		innerWhere:    stmt.Where,
		ancestors:     ancestors,
		innerCanon:    innerCanon,
		orderedTables: orderedTables,
		localIndex:    localIndex,
		ignoredExprs:  inner.redundantExistsExprs,
		childByExpr:   childByExpr,
	}

	if !hasOuterJoin {
		var joinConds []parser.ExprNode
		if !collectInnerJoinPredicates(stmt.From.TableRefs, ctx, &joinConds) {
			return nil, "", nil, false
		}
		relParts := make([]string, 0, len(orderedTables))
		for _, tbl := range orderedTables {
			rel := logicalRelationKey(tbl)
			relParts = append(relParts, encodeLengthPrefixedParts(rel.Database, rel.Table))
		}
		return ctx, encodeLengthPrefixedParts("inner_from", encodeLengthPrefixedParts(relParts...)), joinConds, true
	}

	treeKey, ok := canonicalJoinTreeKey(stmt.From.TableRefs, ctx)
	if !ok {
		return nil, "", nil, false
	}
	return ctx, encodeLengthPrefixedParts("join_tree", treeKey), nil, true
}

func allDistinctRelations(tables []*LogicalTable) bool {
	seen := make(map[relation.Key]bool, len(tables))
	for _, tbl := range tables {
		rel := logicalRelationKey(tbl)
		if seen[rel] {
			return false
		}
		seen[rel] = true
	}
	return true
}

func joinTreeHasOuterJoin(node parser.ResultSetNode) bool {
	switch n := node.(type) {
	case nil:
		return false
	case *parser.TableSource:
		return joinTreeHasOuterJoin(n.Source)
	case *parser.Join:
		if n.Tp == parser.LeftJoin || n.Tp == parser.RightJoin {
			return true
		}
		return joinTreeHasOuterJoin(n.Left) || joinTreeHasOuterJoin(n.Right)
	default:
		return false
	}
}

func collectInnerJoinPredicates(node parser.ResultSetNode, ctx *existsDedupContext, out *[]parser.ExprNode) bool {
	switch n := node.(type) {
	case nil:
		return true
	case *parser.TableName:
		return true
	case *parser.TableSource:
		switch src := n.Source.(type) {
		case *parser.TableName:
			return true
		case *parser.Join, *parser.TableSource:
			return collectInnerJoinPredicates(src, ctx, out)
		default:
			return false
		}
	case *parser.Join:
		if n.NaturalJoin || n.Tp == parser.LeftJoin || n.Tp == parser.RightJoin {
			return false
		}
		if !collectInnerJoinPredicates(n.Left, ctx, out) || !collectInnerJoinPredicates(n.Right, ctx, out) {
			return false
		}
		if len(n.Using) > 0 {
			leftTbl, lOK := singleTableSourceInJoin(n.Left, ctx)
			rightTbl, rOK := singleTableSourceInJoin(n.Right, ctx)
			if !lOK || !rOK {
				return false
			}
			for _, col := range n.Using {
				if col == nil || col.Name.L == "" {
					return false
				}
				*out = append(*out, &parser.BinaryOperationExpr{
					Op: parser.OpEQ,
					L:  &parser.ColumnNameExpr{Name: syntheticBoundCol(leftTbl, col.Name.L)},
					R:  &parser.ColumnNameExpr{Name: syntheticBoundCol(rightTbl, col.Name.L)},
				})
			}
		}
		if n.On != nil && n.On.Expr != nil {
			*out = append(*out, n.On.Expr)
		}
		return true
	default:
		return false
	}
}

func canonicalJoinTreeKey(node parser.ResultSetNode, ctx *existsDedupContext) (string, bool) {
	switch n := node.(type) {
	case *parser.TableSource:
		switch src := n.Source.(type) {
		case *parser.TableName:
			tbl := findInnerTableBySource(src, n.AsName.O, ctx)
			if tbl == nil {
				return "", false
			}
			rel := logicalRelationKey(tbl)
			return encodeLengthPrefixedParts("tbl", strconv.Itoa(ctx.localIndex[tbl]), rel.Database, rel.Table), true
		case *parser.Join, *parser.TableSource:
			return canonicalJoinTreeKey(src, ctx)
		default:
			return "", false
		}
	case *parser.Join:
		if n.NaturalJoin {
			return "", false
		}
		if n.Right == nil {
			return canonicalJoinTreeKey(n.Left, ctx)
		}
		leftKey, ok := canonicalJoinTreeKey(n.Left, ctx)
		if !ok {
			return "", false
		}
		rightKey, ok := canonicalJoinTreeKey(n.Right, ctx)
		if !ok {
			return "", false
		}
		var onKeys []string
		onSeen := make(map[string]bool)
		if len(n.Using) > 0 {
			leftTbl, lOK := singleTableSourceInJoin(n.Left, ctx)
			rightTbl, rOK := singleTableSourceInJoin(n.Right, ctx)
			if !lOK || !rOK {
				return "", false
			}
			for _, col := range n.Using {
				if col == nil || col.Name.L == "" {
					return "", false
				}
				eq := &parser.BinaryOperationExpr{
					Op: parser.OpEQ,
					L:  &parser.ColumnNameExpr{Name: syntheticBoundCol(leftTbl, col.Name.L)},
					R:  &parser.ColumnNameExpr{Name: syntheticBoundCol(rightTbl, col.Name.L)},
				}
				if !collectCanonicalAndConjuncts(eq, ctx, onSeen, &onKeys) {
					return "", false
				}
			}
		}
		if n.On != nil && n.On.Expr != nil {
			if !collectCanonicalAndConjuncts(n.On.Expr, ctx, onSeen, &onKeys) {
				return "", false
			}
		}
		sort.Strings(onKeys)
		return encodeLengthPrefixedParts("join", strconv.Itoa(int(n.Tp)), leftKey, rightKey, encodeLengthPrefixedParts(onKeys...)), true
	default:
		return "", false
	}
}

func singleTableSourceInJoin(node parser.ResultSetNode, ctx *existsDedupContext) (*LogicalTable, bool) {
	switch n := node.(type) {
	case *parser.TableSource:
		if tn, ok := n.Source.(*parser.TableName); ok {
			tbl := findInnerTableBySource(tn, n.AsName.O, ctx)
			return tbl, tbl != nil
		}
		return singleTableSourceInJoin(n.Source, ctx)
	case *parser.Join:
		if n.Right == nil {
			return singleTableSourceInJoin(n.Left, ctx)
		}
		return nil, false
	default:
		return nil, false
	}
}

func findInnerTableBySource(tn *parser.TableName, alias string, ctx *existsDedupContext) *LogicalTable {
	for _, tbl := range ctx.orderedTables {
		if tbl.Node.GetTable() == tn {
			return tbl
		}
	}
	target := alias
	if target == "" && tn != nil {
		target = tn.Name.O
	}
	if target == "" {
		return nil
	}
	folded := ctx.innerCanon.Identifier(target)
	var match *LogicalTable
	for _, tbl := range ctx.orderedTables {
		if ctx.innerCanon.Identifier(tbl.Alias) == folded {
			if match != nil {
				return nil
			}
			match = tbl
		}
	}
	return match
}

func syntheticBoundCol(tbl *LogicalTable, colNameL string) *parser.ColumnName {
	return &parser.ColumnName{
		Table:          parser.NewCIStr(tbl.Alias),
		Name:           parser.NewCIStr(colNameL),
		CachedTableRef: &parser.TableSource{Source: tbl.Node.GetTable()},
	}
}

func collectCanonicalAndConjuncts(expr parser.ExprNode, ctx *existsDedupContext, seen map[string]bool, out *[]string) bool {
	if expr == nil {
		return true
	}
	if ctx.ignoredExprs[expr] {
		return true
	}
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return collectCanonicalAndConjuncts(e.Expr, ctx, seen, out)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			return collectCanonicalAndConjuncts(e.L, ctx, seen, out) &&
				collectCanonicalAndConjuncts(e.R, ctx, seen, out)
		}
	}
	key := canonicalExprKey(expr, ctx)
	if key == "" {
		return false
	}
	if !seen[key] {
		seen[key] = true
		*out = append(*out, key)
	}
	return true
}

func collectCanonicalOrDisjuncts(expr parser.ExprNode, ctx *existsDedupContext, seen map[string]bool, out *[]string) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return collectCanonicalOrDisjuncts(e.Expr, ctx, seen, out)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicOr {
			return collectCanonicalOrDisjuncts(e.L, ctx, seen, out) &&
				collectCanonicalOrDisjuncts(e.R, ctx, seen, out)
		}
	}
	key := canonicalExprKey(expr, ctx)
	if key == "" {
		return false
	}
	if !seen[key] {
		seen[key] = true
		*out = append(*out, key)
	}
	return true
}

func canonicalExprKey(expr parser.ExprNode, ctx *existsDedupContext) string {
	switch e := expr.(type) {
	case nil:
		return ""
	case *parser.ParenthesesExpr:
		return canonicalExprKey(e.Expr, ctx)
	case *parser.ColumnNameExpr:
		return ctx.resolveColumn(e.Name)
	case *parser.ValueExpr:
		return canonicalValueExprKey(e)
	case *parser.UnaryOperationExpr:
		if key := canonicalSignedNumericLiteralKey(e); key != "" {
			return key
		}
		op := e.Op
		if op == parser.OpNot2 {
			op = parser.OpNot
		}
		vk := canonicalExprKey(e.V, ctx)
		if vk == "" {
			return ""
		}
		return encodeLengthPrefixedParts("un", strconv.Itoa(int(op)), vk)
	case *parser.BinaryOperationExpr:
		switch e.Op {
		case parser.OpLogicAnd:
			var parts []string
			seen := make(map[string]bool)
			if !collectCanonicalAndConjuncts(e, ctx, seen, &parts) {
				return ""
			}
			if len(parts) == 1 {
				return parts[0]
			}
			sort.Strings(parts)
			return encodeLengthPrefixedParts("and", encodeLengthPrefixedParts(parts...))
		case parser.OpLogicOr:
			var parts []string
			seen := make(map[string]bool)
			if !collectCanonicalOrDisjuncts(e, ctx, seen, &parts) {
				return ""
			}
			if len(parts) == 1 {
				return parts[0]
			}
			sort.Strings(parts)
			return encodeLengthPrefixedParts("or", encodeLengthPrefixedParts(parts...))
		case parser.OpEQ, parser.OpNE, parser.OpNullEQ, parser.OpPlus, parser.OpMul,
			parser.OpLogicXor, parser.OpAnd, parser.OpOr, parser.OpXor:
			lk := canonicalExprKey(e.L, ctx)
			rk := canonicalExprKey(e.R, ctx)
			if lk == "" || rk == "" {
				return ""
			}
			if rk < lk {
				lk, rk = rk, lk
			}
			return encodeLengthPrefixedParts("bin", strconv.Itoa(int(e.Op)), lk, rk)
		case parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
			lk := canonicalExprKey(e.L, ctx)
			rk := canonicalExprKey(e.R, ctx)
			if lk == "" || rk == "" {
				return ""
			}
			op := e.Op
			if op == parser.OpGT {
				op = parser.OpLT
				lk, rk = rk, lk
			} else if op == parser.OpGE {
				op = parser.OpLE
				lk, rk = rk, lk
			}
			return encodeLengthPrefixedParts("bin", strconv.Itoa(int(op)), lk, rk)
		case parser.OpMinus, parser.OpDiv, parser.OpIntDiv, parser.OpMod, parser.OpLeftShift, parser.OpRightShift:
			lk := canonicalExprKey(e.L, ctx)
			rk := canonicalExprKey(e.R, ctx)
			if lk == "" || rk == "" {
				return ""
			}
			return encodeLengthPrefixedParts("bin", strconv.Itoa(int(e.Op)), lk, rk)
		default:
			return ""
		}
	case *parser.PatternInExpr:
		if e.Sel != nil || len(e.List) == 0 {
			return ""
		}
		ek := canonicalExprKey(e.Expr, ctx)
		if ek == "" {
			return ""
		}
		items := make([]string, 0, len(e.List))
		itemSeen := make(map[string]bool, len(e.List))
		for _, item := range e.List {
			ik := canonicalExprKey(item, ctx)
			if ik == "" {
				return ""
			}
			if !itemSeen[ik] {
				itemSeen[ik] = true
				items = append(items, ik)
			}
		}
		sort.Strings(items)
		return encodeLengthPrefixedParts("in", strconv.FormatBool(e.Not), ek, encodeLengthPrefixedParts(items...))
	case *parser.BetweenExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		lk := canonicalExprKey(e.Left, ctx)
		rk := canonicalExprKey(e.Right, ctx)
		if ek == "" || lk == "" || rk == "" {
			return ""
		}
		return encodeLengthPrefixedParts("between", strconv.FormatBool(e.Not), ek, lk, rk)
	case *parser.IsNullExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		if ek == "" {
			return ""
		}
		return encodeLengthPrefixedParts("isnull", strconv.FormatBool(e.Not), ek)
	case *parser.IsTruthExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		if ek == "" {
			return ""
		}
		return encodeLengthPrefixedParts("istruth", strconv.FormatBool(e.Not), strconv.FormatBool(e.True != 0), ek)
	case *parser.PatternLikeOrIlikeExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		pk := canonicalExprKey(e.Pattern, ctx)
		if ek == "" || pk == "" {
			return ""
		}
		return encodeLengthPrefixedParts("like", strconv.FormatBool(e.Not), strconv.FormatBool(e.IsLike), strconv.Itoa(int(e.Escape)), ek, pk)
	case *parser.PatternRegexpExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		pk := canonicalExprKey(e.Pattern, ctx)
		if ek == "" || pk == "" {
			return ""
		}
		return encodeLengthPrefixedParts("regexp", strconv.FormatBool(e.Not), ek, pk)
	case *parser.CaseExpr:
		valKey := ""
		if e.Value != nil {
			valKey = canonicalExprKey(e.Value, ctx)
			if valKey == "" {
				return ""
			}
		}
		elseKey := ""
		if e.ElseClause != nil {
			elseKey = canonicalExprKey(e.ElseClause, ctx)
			if elseKey == "" {
				return ""
			}
		}
		whenParts := make([]string, 0, len(e.WhenClauses))
		for _, wc := range e.WhenClauses {
			if wc == nil {
				return ""
			}
			wk := canonicalExprKey(wc.Expr, ctx)
			rk := canonicalExprKey(wc.Result, ctx)
			if wk == "" || rk == "" {
				return ""
			}
			whenParts = append(whenParts, encodeLengthPrefixedParts(wk, rk))
		}
		return encodeLengthPrefixedParts("case", valKey, encodeLengthPrefixedParts(whenParts...), elseKey)
	case *parser.RowExpr:
		parts := make([]string, 0, len(e.Values))
		for _, v := range e.Values {
			vk := canonicalExprKey(v, ctx)
			if vk == "" {
				return ""
			}
			parts = append(parts, vk)
		}
		return encodeLengthPrefixedParts("row", encodeLengthPrefixedParts(parts...))
	case *parser.FuncCastExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		if ek == "" || e.Tp == nil {
			return ""
		}
		tpKey := encodeLengthPrefixedParts(
			strconv.Itoa(int(e.Tp.Tp)),
			strconv.Itoa(e.Tp.Flen),
			strconv.Itoa(e.Tp.Decimal),
			strconv.Itoa(int(e.Tp.Flag)),
			strings.ToLower(e.Tp.Charset),
			strings.ToLower(e.Tp.Collate),
		)
		return encodeLengthPrefixedParts("cast", strconv.Itoa(int(e.FunctionType)), strconv.FormatBool(e.ExplicitCharSet), tpKey, ek)
	case *parser.SetCollationExpr:
		ek := canonicalExprKey(e.Expr, ctx)
		if ek == "" {
			return ""
		}
		return encodeLengthPrefixedParts("collate", strings.ToLower(e.Collate), ek)
	case *parser.ExistsSubqueryExpr:
		child := ctx.childByExpr[e]
		if child == nil {
			return ""
		}
		childAncestors := append(ctx.ancestors[:len(ctx.ancestors):len(ctx.ancestors)], ctx.inner)
		ck := canonicalExistsConjunctKey(ctx.inner, ctx.innerWhere, child, childAncestors)
		if ck == "" {
			return ""
		}
		return encodeLengthPrefixedParts("subexists", ck)
	default:
		return ""
	}
}

func canonicalValueExprKey(e *parser.ValueExpr) string {
	if e == nil || e.GetFlag()&parser.FlagHasParamMarker != 0 {
		return ""
	}
	if e.Datum.IsNull() {
		return encodeLengthPrefixedParts("lit", "null")
	}
	switch v := e.Datum.GetValue().(type) {
	case int64:
		return encodeLengthPrefixedParts("lit", "int", strconv.FormatInt(v, 10))
	case uint64:
		return encodeLengthPrefixedParts("lit", "int", strconv.FormatUint(v, 10))
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return ""
		}
		return encodeLengthPrefixedParts("lit", "flt", strconv.FormatFloat(f, 'g', -1, 64))
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return ""
		}
		return encodeLengthPrefixedParts("lit", "flt", strconv.FormatFloat(v, 'g', -1, 64))
	case string:
		var charset, collate string
		if tp := e.GetType(); tp != nil {
			charset = strings.ToLower(tp.Charset)
			collate = strings.ToLower(tp.Collate)
		}
		if charset != "" || collate != "" {
			return encodeLengthPrefixedParts("lit", "str", charset, collate, v)
		}
		return encodeLengthPrefixedParts("lit", "str", v)
	case []byte:
		var charset, collate string
		if tp := e.GetType(); tp != nil {
			charset = strings.ToLower(tp.Charset)
			collate = strings.ToLower(tp.Collate)
		}
		if charset != "" || collate != "" {
			return encodeLengthPrefixedParts("lit", "bytes", charset, collate, string(v))
		}
		return encodeLengthPrefixedParts("lit", "bytes", string(v))
	default:
		if e.Datum.Kind() == parser.KindMysqlDecimal ||
			(e.Datum.Kind() == parser.KindInterface && e.GetType() != nil && e.GetType().Tp == parser.TypeNewDecimal) {
			if s, ok := v.(fmt.Stringer); ok {
				if rat, ok := new(big.Rat).SetString(s.String()); ok {
					return encodeLengthPrefixedParts("lit", "dec", rat.RatString())
				}
			}
		}
		return ""
	}
}

func canonicalSignedNumericLiteralKey(u *parser.UnaryOperationExpr) string {
	if u == nil || (u.Op != parser.OpPlus && u.Op != parser.OpMinus) {
		return ""
	}
	neg := false
	var cur parser.ExprNode = u
	for {
		switch e := cur.(type) {
		case *parser.ParenthesesExpr:
			cur = e.Expr
		case *parser.UnaryOperationExpr:
			if e.Op == parser.OpMinus {
				neg = !neg
				cur = e.V
			} else if e.Op == parser.OpPlus {
				cur = e.V
			} else {
				return ""
			}
		case *parser.ValueExpr:
			if e.GetFlag()&parser.FlagHasParamMarker != 0 || e.Datum.IsNull() {
				return ""
			}
			switch v := e.Datum.GetValue().(type) {
			case int64:
				bi := big.NewInt(v)
				if neg {
					bi.Neg(bi)
				}
				return encodeLengthPrefixedParts("lit", "int", bi.String())
			case uint64:
				bi := new(big.Int).SetUint64(v)
				if neg {
					bi.Neg(bi)
				}
				return encodeLengthPrefixedParts("lit", "int", bi.String())
			case float32:
				f := float64(v)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					return ""
				}
				if neg {
					f = -f
				}
				return encodeLengthPrefixedParts("lit", "flt", strconv.FormatFloat(f, 'g', -1, 64))
			case float64:
				if math.IsNaN(v) || math.IsInf(v, 0) {
					return ""
				}
				if neg {
					v = -v
				}
				return encodeLengthPrefixedParts("lit", "flt", strconv.FormatFloat(v, 'g', -1, 64))
			default:
				if e.Datum.Kind() == parser.KindMysqlDecimal ||
					(e.Datum.Kind() == parser.KindInterface && e.GetType() != nil && e.GetType().Tp == parser.TypeNewDecimal) {
					if s, ok := v.(fmt.Stringer); ok {
						if rat, ok := new(big.Rat).SetString(s.String()); ok {
							if neg {
								rat.Neg(rat)
							}
							return encodeLengthPrefixedParts("lit", "dec", rat.RatString())
						}
					}
				}
				return ""
			}
		default:
			return ""
		}
	}
}

func (ctx *existsDedupContext) resolveColumn(col *parser.ColumnName) string {
	if col == nil {
		return ""
	}
	colNameL := col.GetColumnNameL()
	if colNameL == "" {
		return ""
	}
	if col.CachedTableRef != nil {
		for _, tbl := range ctx.orderedTables {
			if col.CachedTableRef.Source == tbl.Node.GetTable() {
				return encodeLengthPrefixedParts("in", strconv.Itoa(ctx.localIndex[tbl]), colNameL)
			}
		}
		for i := len(ctx.ancestors) - 1; i >= 0; i-- {
			anc := ctx.ancestors[i]
			if anc == nil || len(anc.Tables) == 0 {
				continue
			}
			depth := len(ctx.ancestors) - 1 - i
			for _, pt := range anc.Tables {
				if pt != nil && pt.Node != nil && col.CachedTableRef.Source == pt.Node.GetTable() {
					return encodeLengthPrefixedParts("out", strconv.Itoa(depth), strconv.Itoa(pt.ID), colNameL)
				}
			}
		}
		return ""
	}
	if col.Table.O == "" {
		return ""
	}
	// Check inner tables first (inner aliases shadow outer aliases).
	var innerMatch *LogicalTable
	for _, tbl := range ctx.orderedTables {
		if existenceColumnBelongsTo(col, tbl) {
			if innerMatch != nil {
				return ""
			}
			innerMatch = tbl
		}
	}
	if innerMatch != nil {
		return encodeLengthPrefixedParts("in", strconv.Itoa(ctx.localIndex[innerMatch]), colNameL)
	}
	// Search ancestor scopes from innermost to outermost.
	for i := len(ctx.ancestors) - 1; i >= 0; i-- {
		anc := ctx.ancestors[i]
		if anc == nil || len(anc.Tables) == 0 {
			continue
		}
		ancCanon, ok := parentCanonicalizer(anc)
		if !ok {
			continue
		}
		depth := len(ctx.ancestors) - 1 - i
		targetTable := ancCanon.Identifier(col.Table.O)
		targetSchema := ""
		if col.Schema.O != "" {
			targetSchema = ancCanon.Identifier(col.Schema.O)
		}
		var outerMatch *LogicalTable
		for _, pt := range anc.Tables {
			if pt == nil || ancCanon.Identifier(pt.Alias) != targetTable {
				continue
			}
			if targetSchema != "" && logicalRelationKey(pt).Database != targetSchema {
				continue
			}
			if outerMatch != nil {
				return ""
			}
			outerMatch = pt
		}
		if outerMatch != nil {
			return encodeLengthPrefixedParts("out", strconv.Itoa(depth), strconv.Itoa(outerMatch.ID), colNameL)
		}
	}
	return ""
}

func parentCanonicalizer(parent *LogicalQuery) (relation.Canonicalizer, bool) {
	if parent == nil {
		return relation.Canonicalizer{}, false
	}
	if parent.Root != nil {
		return parent.Root.Canonicalizer(), true
	}
	for _, pt := range parent.Tables {
		if pt != nil && pt.Node != nil {
			return pt.Node.Canonicalizer(), true
		}
	}
	return relation.Canonicalizer{}, false
}

func encodeLengthPrefixedParts(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(strconv.Itoa(len(p)))
		b.WriteByte(':')
		b.WriteString(p)
		b.WriteByte(';')
	}
	return b.String()
}
