package cost

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// orderedNestedExistsLimit rates the complete alternative after ORDER BY and
// LIMIT. The original candidate remains available for the same physical design.
func (b *InternalWhatIfBackend) orderedNestedExistsLimit(query *LogicalQuery, outer, original *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if original == nil || original.Operator != PlanLimit || len(original.Children) != 1 || original.Children[0] == nil ||
		outer == nil || outer.Operator != PlanIndexScan || !outer.Pipeline ||
		len(outer.UsedIndexes) != 1 || subquery == nil || subquery.Type != SubqueryTypeExists ||
		subquery.Query == nil || len(subquery.Query.Subqueries) != 1 {
		return nil
	}
	stmt, ok := simpleExistsSelect(query)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 ||
		query.Tables[0].Node.OrderFields.Len() != len(stmt.OrderBy.Items) ||
		queryCalculatesFoundRows(query) || !isPositiveExistsConjunct(stmt.Where, subquery) {
		return nil
	}
	count, countOK := planDetailInt64(original.Details, "count")
	offset, offsetOK := planDetailInt64(original.Details, "offset")
	if !countOK || !offsetOK || count <= 0 {
		return nil
	}
	middle := subquery.Query
	middleStmt, ok := simpleExistsSelect(middle)
	if !ok || middleStmt.Limit != nil {
		return nil
	}
	nested := middle.Subqueries[0]
	if !isPositiveExistsConjunct(middleStmt.Where, nested) {
		return nil
	}
	deep := nested.Query
	deepStmt, ok := simpleExistsSelect(deep)
	if !ok || deepStmt.Limit != nil || len(deep.Subqueries) != 0 {
		return nil
	}

	outerTable, middleTable, deepTable := query.Tables[0], middle.Tables[0], deep.Tables[0]
	ordered := b.orderedExistsDriver(outerTable, outer, design, options)
	if ordered == nil {
		return nil
	}
	middleLookup, middleMean := b.nestedExistsLookup(subquery, outerTable, middleTable, nested.PredicateExpr, design, options)
	if middleLookup == nil {
		return nil
	}
	deepLookup, deepMean := b.nestedExistsLookup(nested, middleTable, deepTable, nil, design, options)
	if deepLookup == nil {
		return nil
	}

	// Estimate the probability of finding a qualifying order and item from
	// marginal frequencies. Charge the full lookup fanout for every probed
	// customer, including misses. LIMIT may stop only between those probes.
	deepHit := -math.Expm1(-deepMean)
	hitRate := -math.Expm1(-middleMean * deepHit)
	executions := planCostRows(ordered)
	expectedMatches := math.Floor(float64(executions) * hitRate)
	probe := buildNestedLoopPlan(middleLookup, deepLookup, 1, 1, nested.Correlations)
	semijoin := buildFirstMatchSubqueryPlan(ordered, probe, executions, subquery)
	semijoin.Details["strategy"] = "ORDERED_NESTED_EXISTS"
	// Preserve the logical estimate common to all physical designs. The hit
	// rate is work evidence for LIMIT, not a new logical cardinality model.
	semijoin.OutputRows = original.Children[0].OutputRows
	if expectedMatches < 1 {
		// A zero estimate must not fall back to semantic OutputRows and
		// inadvertently discount a full scan of the customer range.
		return buildLimitPlanWithCostPolicy(semijoin, count, offset, false, false)
	}
	semijoin.CostRows = clampRows(expectedMatches)
	return buildLimitPlanWithCostEarlyStop(semijoin, count, offset)
}

func simpleExistsSelect(query *LogicalQuery) (*parser.SelectStmt, bool) {
	if query == nil {
		return nil, false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	return stmt, ok && len(query.Tables) == 1 && query.Tables[0].Node != nil && query.Tables[0].Node.IsPhysical() &&
		stmt.GroupBy == nil && stmt.Having == nil && !stmt.Distinct && stmt.LockInfo == nil &&
		len(query.Windows) == 0 && queryAggregateCount(query) == 0
}

func isPositiveExistsConjunct(where parser.ExprNode, subquery *LogicalSubquery) bool {
	if subquery == nil || subquery.Location != "WHERE" || subquery.Type != SubqueryTypeExists ||
		!subquery.Correlated || subquery.HasResidualCorrelation || len(subquery.Correlations) == 0 {
		return false
	}
	switch expr := where.(type) {
	case *parser.ParenthesesExpr:
		return isPositiveExistsConjunct(expr.Expr, subquery)
	case *parser.BinaryOperationExpr:
		return expr.Op == parser.OpLogicAnd &&
			(isPositiveExistsConjunct(expr.L, subquery) || isPositiveExistsConjunct(expr.R, subquery))
	case *parser.ExistsSubqueryExpr:
		return !expr.Not && expr == subquery.PredicateExpr
	}
	return false
}

func (b *InternalWhatIfBackend) orderedExistsDriver(table *LogicalTable, outer *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	info := b.tableInfoForLogical(table)
	if info == nil || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") || len(info.Meta.Partitions) != 0 {
		return nil
	}
	method := outer.Details["access_method"]
	if method != string(AccessMethodIndexRef) && method != string(AccessMethodIndexEqRef) &&
		method != string(AccessMethodIndexRangeScan) && method != string(AccessMethodIndexScan) {
		return nil
	}
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeOrderBy, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range resolved.Indexes {
		if index == nil || index.Name != outer.UsedIndexes[0].Name {
			continue
		}
		// A secondary InnoDB key also orders its fixed prefix by the
		// single-column clustered key. Keep the shared index immutable.
		key := *index
		if stats := info.GetStats(); !index.IsPrimary && stats != nil && stats.OptimizerSwitches.UsesIndexExtensions() {
			if pk := info.GetPrimaryKeyColumns("", ""); len(pk) == 1 && !slices.Contains(index.ColumnsL, pk[0]) {
				key.ColumnsL = append(slices.Clone(index.ColumnsL), pk[0])
			}
		}
		fixed := fixedOrderColumns(table.Node, info)
		ordering, support := indexOrder(&key, table.Node, info, design, options.PlanConstraints, fixed)
		if support != orderSupported {
			return nil
		}
		if len(ordering) > 1 {
			varying := 0
			for _, part := range ordering {
				if !fixed[part.Column] {
					varying++
				}
			}
			if varying != 1 {
				return nil
			}
		}
		driver := *outer
		driver.Properties.Ordering = ordering
		return &driver
	}
	return nil
}

func (b *InternalWhatIfBackend) nestedExistsLookup(subquery *LogicalSubquery, parent, table *LogicalTable,
	nestedPredicate parser.ExprNode, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, float64) {
	info, parentInfo := b.tableInfoForLogical(table), b.tableInfoForLogical(parent)
	if info == nil || info.Meta == nil || parentInfo == nil || len(info.Meta.Partitions) != 0 {
		return nil, 0
	}
	var unboundParentColumn string
	parentSelectivity, selectivity := 1.0, 1.0
	columns := make(map[string]bool)
	bindings := nestedExistsParentBindings(parent)
	countedParentBindings := make(map[string]bool)
	canonical := parent.Node.Canonicalizer()
	parentName := canonical.Identifier(parent.Alias)
	for _, correlation := range subquery.Correlations {
		inner, ref, ok := splitInnerOuterCorrelation(correlation)
		if !ok || correlation.Op != parser.OpEQ || inner.TableID != table.ID || canonical.Identifier(ref.Table) != parentName || columns[inner.Column] {
			return nil, 0
		}
		left, right := info.GetColumn(inner.Column), parentInfo.GetColumn(ref.Column)
		if left == nil || right == nil || left.IsNullable || right.IsNullable ||
			left.DataTypeClass != db.ColumnDataTypeInt || right.DataTypeClass != db.ColumnDataTypeInt ||
			!sameIntegerKeyType(left.ColumnType, right.ColumnType) {
			return nil, 0
		}
		columns[inner.Column] = true
		if value, bound := bindings[ref.Column]; bound {
			selectivity *= nestedExistsBoundSelectivity(info, inner.Column, value)
			if !countedParentBindings[ref.Column] {
				parentSelectivity *= nestedExistsBoundSelectivity(parentInfo, ref.Column, value)
				countedParentBindings[ref.Column] = true
			}
			continue
		}
		// A single-column NDV cannot estimate the number of distinct
		// tuples when another correlation also varies between probes.
		if unboundParentColumn != "" {
			return nil, 0
		}
		unboundParentColumn = ref.Column
	}
	parentNDV := 1.0
	if unboundParentColumn != "" {
		ndv, _, warning := b.columnNDV(parent, unboundParentColumn)
		if warning != "" {
			return nil, 0
		}
		parentNDV = ndv
	}

	// The lookup must bind every correlation and local equality. Other
	// filters or Boolean shapes are evaluated by the existing strategies.
	dnf := table.Node.GetWhereDNF()
	local, nestedPredicates := 0, 0
	if dnf != nil && len(dnf.Conjuncts) > 0 {
		if dnf.Overflow || len(dnf.Conjuncts) != 1 {
			return nil, 0
		}
		conjunct := dnf.Conjuncts[0]
		for _, condition := range conjunct.OtherConditions.Data() {
			if condition != nestedPredicate {
				return nil, 0
			}
			nestedPredicates++
		}
		for _, condition := range conjunct.OpConditions.Data() {
			if condition == nil || condition.Code != explain.OpConditionCodeEq {
				return nil, 0
			}
			if condition.Value == nil && columns[condition.ColumnL] {
				continue // Correlations supplied by the parent lookup.
			}
			if columns[condition.ColumnL] || !fixedOrderKeyValue(info, condition.ColumnL, condition.Value) {
				return nil, 0
			}
			local++
			columns[condition.ColumnL] = true
			selectivity *= clampSelectivity(estimateExprTreeSelectivity(condition.Expr, info))
		}
	}
	if countConjuncts(subquery.CorrelationExpr) != len(subquery.Correlations)+local+nestedPredicates {
		return nil, 0
	}
	// Select among complete prefixes so a narrower key cannot hide an eligible probe.
	lookup, _, _ := b.chooseParameterizedLookup(table, subquery.Correlations, nil, design, &PlanNode{}, options, len(columns), nil)
	if len(lookup.Children) != 0 || lookup.Details["matched_prefix"] != len(columns) {
		return nil, 0
	}
	if parentSelectivity == 0 {
		return lookup, 0
	}
	// Compare the filtered inner population with the outer keys in the same
	// bound domain, using marginal selectivities when joint statistics are absent.
	parentKeys := math.Max(parentNDV*parentSelectivity, 1)
	filteredRows := float64(info.GetTableRows()) * selectivity
	return lookup, math.Min(filteredRows/parentKeys, float64(lookup.RowsExamined))
}

// MySQL COLUMN_TYPE includes an optional integer display width. Both UNSIGNED
// and ZEROFILL imply an unsigned value domain.
var integerKeyDeclaration = regexp.MustCompile(`^(tinyint|smallint|mediumint|int|bigint)(\([0-9]+\))?( unsigned| zerofill| unsigned zerofill)?$`)

func sameIntegerKeyType(left, right string) bool {
	if left == right {
		return left != ""
	}
	l := integerKeyDeclaration.FindStringSubmatch(left)
	r := integerKeyDeclaration.FindStringSubmatch(right)
	return l != nil && r != nil && l[1] == r[1] && (l[3] == "") == (r[3] == "")
}

func nestedExistsParentBindings(table *LogicalTable) map[string]int64 {
	dnf := table.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	bindings := make(map[string]int64)
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil || condition.Code != explain.OpConditionCodeEq {
			continue
		}
		value, ok := integerCostValue(condition.Value)
		if !ok {
			continue
		}
		if previous, exists := bindings[condition.ColumnL]; exists && previous != value {
			return nil
		}
		bindings[condition.ColumnL] = value
	}
	return bindings
}

func nestedExistsBoundSelectivity(info *db.TableInfo, column string, value int64) float64 {
	if stats := info.GetColumnStats(column); stats != nil {
		if minValue, ok := integerCostValue(stats.MinValue); ok && value < minValue {
			return 0
		}
		if maxValue, ok := integerCostValue(stats.MaxValue); ok && value > maxValue {
			return 0
		}
	}
	return clampSelectivity(estimateEqualitySelectivityWithIndex(column, value, info))
}
