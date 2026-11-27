package cost

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// OrderedProbeStatisticsIdentity identifies the typed catalog and sample data
// against which a separately acquired ordered probe census must be replayed.
// Callers must also establish that the underlying data is the same snapshot.
func OrderedProbeStatisticsIdentity(infos map[relation.Key]*db.TableInfo) string {
	return composeStatsFingerprint(nil, infos)
}

// existsLinearChain walks a linear positive-EXISTS chain starting at query
// (outer -> sub1 -> sub2 -> ...). Returns nil if query is not a single-table
// linear chain of length >= 2.
func existsLinearChain(query *LogicalQuery, options OptimizeOptions) []*LogicalQuery {
	if !options.WholeQueryCost || query == nil || query.CTE != nil || query.JoinTree != nil || query.OuterJoin != nil {
		return nil
	}
	var chain []*LogicalQuery
	cur := query
	for {
		stmt, ok := simpleExistsSelect(cur)
		if !ok {
			return nil
		}
		if len(chain) > 0 && (stmt.Limit != nil || stmt.OrderBy != nil) {
			return nil
		}
		chain = append(chain, cur)
		if len(cur.Subqueries) == 0 {
			break
		}
		if len(cur.Subqueries) != 1 {
			return nil
		}
		sub := cur.Subqueries[0]
		if sub == nil || sub.Query == nil || !isPositiveExistsConjunct(stmt.Where, sub) {
			return nil
		}
		cur = sub.Query
	}
	if len(chain) < 2 {
		return nil
	}
	return chain
}

// The outer population and its rank do not depend on the first matching
// middle row. Physical read counts do require the recorded lookup order.
// ProbeWorkCounts records exact lookup counts for 2-level (outer -> leaf) and
// 3-level (outer -> middle -> leaf) chains; deeper chains retain exact outer
// rank and cardinality while falling back to modeled inner probe costs.
func (b *InternalWhatIfBackend) matchesObservedNestedLookups(query *LogicalQuery, design *PhysicalDesign, options OptimizeOptions, probe *existenceProbe, p *OrderedProbeProfile) bool {
	if p == nil || probe == nil || len(p.Levels) < 2 || len(p.Levels) > 3 {
		return false
	}
	chain := existsLinearChain(query, options)
	if len(chain) != len(p.Levels) {
		return false
	}
	curProbe := probe
	for i := 1; i < len(chain); i++ {
		if curProbe == nil {
			return false
		}
		isLeaf := i == len(chain)-1
		if isLeaf {
			if curProbe.child != nil || len(curProbe.children) != 0 {
				return false
			}
		} else {
			if curProbe.child == nil || len(curProbe.children) != 1 {
				return false
			}
		}
		t := chain[i].Tables[0]
		if !matchesObservedLookup(t, b.tableInfoForLogical(t), p.Levels[i], curProbe.lookup, design, options, p.levelOrderKey(i), !isLeaf) {
			return false
		}
		curProbe = curProbe.child
	}
	return true
}

// observedNestedPopulation checks the joint population's snapshot and logical
// bindings. Its full result cardinality is independent of lookup strategy.
func (b *InternalWhatIfBackend) observedNestedPopulation(query *LogicalQuery, options OptimizeOptions) *OrderedProbeProfile {
	if orderedProbeIdentity(b.DBCtx) == "" {
		return nil
	}
	p := orderedProbeProfile(b.DBCtx)
	if p == nil || p.StatisticsIdentity != b.planningSnapshot(true) {
		return nil
	}
	chain := existsLinearChain(query, options)
	if len(chain) != len(p.Levels) {
		return nil
	}
	var parent *LogicalTable
	for i, q := range chain {
		stmt := q.Statement.(*parser.SelectStmt)
		table := q.Tables[0]
		info := b.tableInfoForLogical(table)
		level := p.Levels[i]
		if info == nil || info.Meta == nil || level.Relation != logicalRelationKey(table) {
			return nil
		}
		if i == 0 && !censusUniqueKey(info, p.OuterKey) {
			return nil
		}
		var nested parser.ExprNode
		if len(q.Subqueries) == 1 {
			nested = q.Subqueries[0].PredicateExpr
		}
		if !matchesObservedProbeLevel(stmt.Where, nested, table, parent, info, level, q.redundantExistsExprs) {
			return nil
		}
		parent = table
	}
	return p
}

// The census identifies one row per key. Historical catalogs can prove a
// primary key directly. A secondary key must establish non-null uniqueness
// across the complete column set.
func censusUniqueKey(info *db.TableInfo, cols []string) bool {
	if info == nil || len(cols) == 0 {
		return false
	}
	sameColSet := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for _, c := range a {
			if !slices.Contains(b, c) {
				return false
			}
		}
		return true
	}
	if pk := info.GetPrimaryKeyColumns("", ""); sameColSet(pk, cols) {
		return true
	}
	for _, name := range cols {
		column := info.GetColumn(name)
		if column == nil || column.IsNullable {
			return false
		}
	}
	for _, index := range info.GetVirtualIndexes() {
		if !index.IsUnique || !sameColSet(index.ColumnsL, cols) {
			continue
		}
		fullWidth := true
		for i := range index.ColumnsL {
			if !info.IndexPartCoversValue(index, i) {
				fullWidth = false
				break
			}
		}
		if fullWidth {
			return true
		}
	}
	return false
}

// The recorded r-th hit at position x maps to hit H-r+1 at position N-x+1
// in strict reverse order. Only the forward prefix has measured lookup counts.
// For unsampled ranks assume uniformly distributed hits within the unobserved
// interval: the expected k-th hit among N positions and H hits is k*(N+1)/(H+1).
func observedOuterPrefix(query *LogicalQuery, p *OrderedProbeProfile, required int64) (counts ProbeWorkCounts, exactRank, measuredWork bool) {
	if required > p.Full.Hits {
		return p.Full, true, true // Every order exhausts the same full input.
	}
	order := query.Statement.(*parser.SelectStmt).OrderBy
	same, reverse := false, false
	if order != nil && len(p.OuterKey) > 0 {
		isFixed := func(col string) bool {
			return slices.ContainsFunc(p.Levels[0].Filters, func(f ProbeFilter) bool { return f.Column == col })
		}
		// Remaining non-constant columns of OuterKey determine the unique order.
		var requiredKey []string
		for _, col := range p.OuterKey {
			if !isFixed(col) {
				requiredKey = append(requiredKey, col)
			}
		}
		if len(requiredKey) == 0 {
			// All columns of the unique key are fixed to constants (at most 1 row).
			same = true
		} else {
			matched := 0
			allSame, allReverse := true, true
			for _, item := range order.Items {
				column, ok := item.Expr.(*parser.ColumnNameExpr)
				if !ok || !existenceColumnBelongsTo(column.Name, query.Tables[0]) {
					allSame, allReverse = false, false
					break
				}
				colName := column.Name.Name.L
				if isFixed(colName) {
					continue
				}
				if colName != requiredKey[matched] {
					allSame, allReverse = false, false
					break
				}
				if item.Desc != p.OuterDescending {
					allSame = false
				}
				if item.Desc == p.OuterDescending {
					allReverse = false
				}
				matched++
				if matched == len(requiredKey) {
					break // The unique key resolves all ties, independently of later keys.
				}
			}
			if matched == len(requiredKey) {
				same, reverse = allSame, allReverse
			}
		}
	}
	var start int64
	n, h, k := p.Full.Bindings, p.Full.Hits, required
	if (same || reverse) && p.Required <= h {
		cut, rank := p.Prefix.Bindings, p.Required
		if reverse {
			cut, rank = n-cut+1, h-rank+1
		}
		if required == rank {
			if same {
				return p.Prefix, true, true
			}
			return ProbeWorkCounts{Bindings: cut, Hits: rank}, true, false
		}
		if required < rank {
			n, h = cut-1, rank-1
		} else {
			start = cut
			n, h, k = n-cut, h-rank, k-rank
		}
	}
	if n == h {
		return ProbeWorkCounts{Bindings: start + k, Hits: required}, true, false
	}
	rank := int64(math.Ceil(float64(k) * float64(n+1) / float64(h+1)))
	return ProbeWorkCounts{Bindings: start + min(n-h+k, max(k, rank)), Hits: required}, false, false
}

func matchesObservedProbeLevel(expr, nested parser.ExprNode, table, parent *LogicalTable, info *db.TableInfo, level ProbeLevel, redundant map[parser.ExprNode]bool) bool {
	filters := slices.Clone(level.Filters)
	links := slices.Clone(level.Links)
	var consume func(parser.ExprNode) bool
	consume = func(expr parser.ExprNode) bool {
		if (nested != nil && expr == nested) || redundant[expr] {
			return true
		}
		if paren, ok := expr.(*parser.ParenthesesExpr); ok {
			return consume(paren.Expr)
		}
		eq, ok := expr.(*parser.BinaryOperationExpr)
		if !ok {
			return false
		}
		if eq.Op == parser.OpLogicAnd {
			return consume(eq.L) && consume(eq.R)
		}
		if eq.Op != parser.OpEQ {
			return false
		}
		column, other := eq.L, eq.R
		local, ok := column.(*parser.ColumnNameExpr)
		if !ok || !existenceColumnBelongsTo(local.Name, table) {
			local, ok = other.(*parser.ColumnNameExpr)
			if !ok || !existenceColumnBelongsTo(local.Name, table) {
				return false
			}
			other = column
		}
		name := local.Name.Name.L
		if bound, ok := other.(*parser.ColumnNameExpr); ok {
			if parent == nil || !existenceColumnBelongsTo(bound.Name, parent) {
				return false
			}
			i := slices.Index(links, ProbeLink{Column: name, ParentColumn: bound.Name.Name.L})
			if i < 0 {
				return false
			}
			links = slices.Delete(links, i, i+1)
			return true
		}
		literal, ok := other.(*parser.ValueExpr)
		if !ok || !fixedOrderKeyValue(info, name, literal.GetValue()) {
			return false
		}
		filter := ProbeFilter{Column: name}
		switch value := literal.GetValue().(type) {
		case string:
			// The census compares under the column's native collation.
			meta := info.GetColumn(name)
			if literal.GetType() == nil || literal.GetType().Charset != meta.CharacterSetName {
				return false
			}
			filter.Kind, filter.Value = "string", value
		default:
			n, ok := existenceInteger(value)
			if !ok {
				return false
			}
			filter.Kind, filter.Value = "integer", strconv.FormatInt(n, 10)
		}
		i := slices.Index(filters, filter)
		if i < 0 {
			return false
		}
		filters = slices.Delete(filters, i, i+1)
		return true
	}
	return consume(expr) && len(filters) == 0 && len(links) == 0
}

func matchesObservedLookup(table *LogicalTable, info *db.TableInfo, level ProbeLevel, lookup *PlanNode, design *PhysicalDesign, options OptimizeOptions, orderKey []string, needsOrder bool) bool {
	if info == nil || info.Meta == nil || len(info.Meta.Partitions) != 0 || !strings.EqualFold(info.Meta.Engine, "InnoDB") {
		return false
	}
	if lookup == nil || len(lookup.UsedIndexes) != 1 || lookup.UsedIndexes[0].Relation != level.Relation {
		return false
	}
	matched, ok := planDetailInt64(lookup.Details, "matched_prefix")
	if !ok || matched != int64(len(level.Filters)+len(level.Links)) {
		return false
	}
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return false
	}
	for _, index := range resolved.Indexes {
		if index == nil || index.Name != lookup.UsedIndexes[0].Name || matched > int64(len(index.ColumnsL)) {
			continue
		}
		for i, col := range index.ColumnsL[:matched] {
			// A real prefix index may include extra rows sharing only a prefix
			// of the literal. Those extra leaf probes are outside this census.
			if !info.IndexPartCoversValue(index, i) {
				return false
			}
			if !slices.ContainsFunc(level.Filters, func(f ProbeFilter) bool { return f.Column == col }) &&
				!slices.ContainsFunc(level.Links, func(l ProbeLink) bool { return l.Column == col }) {
				return false
			}
		}
		if !needsOrder || index.IsUnique && int64(len(index.ColumnsL)) == matched {
			return true
		}
		if !censusUniqueKey(info, orderKey) {
			return false // Tied intermediate rows need not encounter the same first witness.
		}
		boundPrefix := index.ColumnsL[:matched]
		var remaining []string
		for _, col := range orderKey {
			if !slices.Contains(boundPrefix, col) {
				remaining = append(remaining, col)
			}
		}
		if len(remaining) == 0 {
			return true // The matched prefix already fixes every column of the unique order key.
		}
		if int64(len(index.ColumnsL)) == matched {
			// InnoDB copies the clustered key's non-duplicated columns in order
			// into the secondary extension. A descending or unrecorded suffix
			// cannot prove the ascending witness traversal used by this census.
			primary := clusteredOrderIndex(design, table.Node, info)
			if index.IsPrimary || index.PartOrder(0).Unordered || info.GetStats() == nil ||
				!info.GetStats().OptimizerSwitches.UsesIndexExtensions() || primary == nil {
				return false
			}
			var pkSuffix []string
			for i, col := range primary.ColumnsL {
				if slices.Contains(boundPrefix, col) {
					continue
				}
				part := primary.PartOrder(i)
				if !info.IndexPartCoversValue(primary, i) || part.Unordered || part.Direction != "ASC" {
					return false
				}
				pkSuffix = append(pkSuffix, col)
			}
			return slices.Equal(pkSuffix, remaining)
		}
		if int(matched)+len(remaining) > len(index.ColumnsL) {
			return false
		}
		for i, want := range remaining {
			pos := int(matched) + i
			part := index.PartOrder(pos)
			if index.ColumnsL[pos] != want || !info.IndexPartCoversValue(index, pos) || part.Unordered || part.Direction != "ASC" {
				return false
			}
		}
		return true
	}
	return false
}
