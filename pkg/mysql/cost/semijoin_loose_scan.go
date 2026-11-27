package cost

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// correlatedLooseScanWork captures validated single-level correlated EXISTS
// reverse-driver parameters shared between LooseScan and single-level
// ReverseWitnessWeedout.
type correlatedLooseScanWork struct {
	correlations    []LogicalJoinPredicate // deduplicated inner->outer equality pairs
	suffix          *explain.OpCondition
	lookupResiduals int
	parentRows      int64
}

// buildUnifiedLooseScan is the unified LooseScan operator for positive
// correlated EXISTS semijoins on a single-table outer query. It evaluates both
// single-level correlated LooseScan and multi-level (k >= 3) flattened-chain
// LooseScan and returns the lowest-cost legal plan.
func (b *InternalWhatIfBackend) buildUnifiedLooseScan(scope *SemiJoinScope, nest []semiJoinRelation,
	outer *PlanNode, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if scope == nil || scope.RootEdge == nil || scope.OuterQuery == nil || outer == nil ||
		scope.RootEdge.Polarity == SemiJoinAnti || scope.RootEdge.AllowedStrategies&db.SemijoinLooseScan == 0 ||
		len(scope.OuterQuery.Tables) != 1 {
		return nil
	}
	best := b.buildCorrelatedLooseScanSubqueryPlan(scope.OuterQuery, outer, scope.RootEdge.ChildSubquery, design, options)
	if len(nest) >= 3 && (outer.Operator == PlanIndexScan || outer.Operator == PlanTableScan) {
		best = cheapestPlanNode(best, b.buildChainLooseScan(nest, outer, design, options))
	}
	return best
}

// buildCorrelatedLooseScanSubqueryPlan evaluates single-level correlated EXISTS
// LooseScan. In WholeQueryCost mode it enforces full type/collation/non-null
// correlation invariants via estimateCorrelatedLooseScanWork; when
// WholeQueryCost is false it preserves classic EXPLAIN calibration.
func (b *InternalWhatIfBackend) buildCorrelatedLooseScanSubqueryPlan(query *LogicalQuery, outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if query == nil || outer == nil || subquery == nil || subquery.Type != SubqueryTypeExists ||
		len(query.Tables) != 1 || subquery.Query == nil || len(subquery.Query.Tables) != 1 || len(subquery.Correlations) == 0 {
		return nil
	}
	innerTable := subquery.Query.Tables[0]
	localEqualities := make(map[string]bool)
	corrInnerCols := make(map[string]bool)
	corrOuterCols := make(map[string]bool)
	outerToInner := make(map[string]ColumnRef)
	var work *correlatedLooseScanWork
	if options.WholeQueryCost {
		if !b.allowsExistsStrategy(query, subquery, db.SemijoinLooseScan) {
			return nil
		}
		work = b.estimateCorrelatedLooseScanWork(query, subquery)
		if work == nil {
			return nil
		}
		for _, corr := range work.correlations {
			corrInnerCols[corr.Left.Column] = true
			corrOuterCols[corr.Right.Column] = true
			outerToInner[corr.Right.Column] = corr.Left
		}
		localEqualities[work.suffix.ColumnL] = true
	} else {
		correlation := subquery.Correlations[0]
		if correlation.Left.TableID != innerTable.ID || correlation.Left.Column == "" || correlation.Right.Column == "" {
			return nil
		}
		corrInnerCols[correlation.Left.Column] = true
		corrOuterCols[correlation.Right.Column] = true
		outerToInner[correlation.Right.Column] = correlation.Left
		if innerTable.Node != nil && innerTable.Node.GetWhereDNF() != nil {
			for _, conjunct := range innerTable.Node.GetWhereDNF().Conjuncts {
				if conjunct == nil || conjunct.OpConditions == nil {
					continue
				}
				for _, condition := range conjunct.OpConditions.Data() {
					if condition == nil || condition.Code != explain.OpConditionCodeEq || condition.Value == nil {
						continue
					}
					column := strings.ToLower(condition.ColumnL)
					if !corrInnerCols[column] {
						localEqualities[column] = true
					}
				}
			}
		}
	}
	// With no suffix filter, FirstMatch is the classic correlated-EXISTS path.
	if len(localEqualities) == 0 || len(corrInnerCols) == 0 {
		return nil
	}

	info := b.tableInfoForLogical(innerTable)
	if info == nil || info.GetTableRows() <= 0 {
		return nil
	}
	innerIndexes, err := resolveLogicalTableIndexes(design, innerTable, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	prefixLen := len(corrInnerCols)
	var candidateInnerIndexes []*db.VirtualIndex
	for _, index := range innerIndexes.Indexes {
		if index == nil || len(index.ColumnsL) < prefixLen+len(localEqualities) || index.PartOrder(0).Unordered {
			continue
		}
		matchedPrefix := 0
		fullWidth := true
		for i := 0; i < prefixLen; i++ {
			if index.PartOrder(i).Unordered || !corrInnerCols[index.ColumnsL[i]] {
				break
			}
			if work != nil && !info.IndexPartCoversValue(index, i) {
				fullWidth = false
				break
			}
			matchedPrefix++
		}
		if matchedPrefix != prefixLen || !fullWidth {
			continue
		}
		matchedSuffix := 0
		for i, column := range index.ColumnsL[prefixLen:] {
			if index.PartOrder(prefixLen+i).Unordered || !localEqualities[column] {
				break
			}
			if work != nil && !info.IndexPartCoversValue(index, prefixLen+i) {
				fullWidth = false
				break
			}
			matchedSuffix++
		}
		if matchedSuffix != len(localEqualities) || !fullWidth {
			continue
		}
		if work != nil && !coveringIndexColumns(innerTable.Node, index, info, true) {
			continue
		}
		candidateInnerIndexes = append(candidateInnerIndexes, index)
	}
	if len(candidateInnerIndexes) == 0 {
		return nil
	}

	outerTable := query.Tables[0]
	var outerIndex *db.VirtualIndex
	outerIndexes, err := resolveLogicalTableIndexes(design, outerTable, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range outerIndexes.Indexes {
		if index == nil || len(index.ColumnsL) == 0 || (!index.IsPrimary && !index.IsUnique) {
			continue
		}
		if work != nil {
			if !index.IsPrimary || len(index.ColumnsL) != len(corrOuterCols) {
				continue
			}
			allBound := true
			for _, col := range index.ColumnsL {
				if !corrOuterCols[col] {
					allBound = false
					break
				}
			}
			if !allBound {
				continue
			}
		} else {
			if !corrOuterCols[index.ColumnsL[0]] {
				continue
			}
		}
		if outerIndex == nil || preferLooseScanOuterIndex(index, outerIndex) {
			outerIndex = index
		}
	}
	if outerIndex == nil {
		return nil
	}

	tableRows := info.GetTableRows()
	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	model := costCtx.Cost
	var workLookupAttempts, workCostRows int64
	lookupCPU := model.RowEvaluateCost
	if work != nil {
		frequency, known := existenceLocalEqualityFrequency(info, work.suffix)
		if !known || frequency <= 0 {
			return nil
		}
		// A whole-table prefix NDV or mean ref fanout cannot tell how
		// matches are distributed across keys. Price at most one lookup
		// per estimated matching row until conditional group evidence exists.
		workLookupAttempts = clampRows(float64(tableRows) * frequency)
		// Each distinct key can fetch at most one row. Any row that also
		// passes the local residual belongs to the independently filtered
		// parent population. Use their intersection bound without assuming
		// independence or discounting the work of unsuccessful lookups.
		matches := workLookupAttempts
		if work.parentRows > 0 {
			matches = minInt64(matches, work.parentRows)
		}
		workCostRows = minInt64(matches, planCostRows(outer))
		lookupCPU *= float64(1 + work.lookupResiduals)
	}
	probeReadCost := model.IOBlockReadCost
	if options.WholeQueryCost {
		outerInfo := b.tableInfoForLogical(outerTable)
		probeReadCost = refReadCost(costCtx, outerInfo, outerIndex, 1, false)
	}
	probeCost := probeReadCost + lookupCPU
	lookupMethod := AccessMethodIndexRef
	if len(outerIndex.ColumnsL) == len(corrOuterCols) {
		lookupMethod = AccessMethodIndexEqRef
	}

	var paramBy []string
	for _, col := range outerIndex.ColumnsL {
		if ref, ok := outerToInner[col]; ok {
			paramBy = append(paramBy, ref.Table+"."+ref.Column)
		}
	}
	var bestPlan *PlanNode
	var bestIndex *db.VirtualIndex
	for _, innerIndex := range candidateInnerIndexes {
		indexReadCost := indexOnlyReadCost80(costCtx, innerIndex, tableRows)
		if work != nil {
			indexReadCost = workIndexReadCost(costCtx, innerIndex, info, tableRows)
		}
		details := map[string]any{
			"location": subquery.Location, "strategy": "LOOSE_SCAN", "outer_lookup_index": outerIndex.Name,
		}
		var lookupAttempts, costRows int64
		scanEvaluations := tableRows
		if work != nil {
			lookupAttempts = workLookupAttempts
			costRows = workCostRows
			matches := lookupAttempts
			if work.parentRows > 0 {
				matches = minInt64(matches, work.parentRows)
			}
			details["lookup_attempts_estimate"] = lookupAttempts
			details["lookup_estimate_basis"] = "suffix_row_marginal"
			details["lookup_residual_predicates"] = work.lookupResiduals
			details["lookup_matches_upper_estimate"] = matches
			details["lookup_output_upper_estimate"] = costRows
		} else {
			// Preserve the classic EXPLAIN calibration, which prices a representative
			// per leading group and applies the default predicate selectivity.
			rowsPerGroup := classicRowsPerLookup(info, innerIndex, 1)
			if rowsPerGroup <= 0 || rowsPerGroup == math.MaxInt64 {
				continue
			}
			localFilter := localPredicateSelectivity(subquery.CorrelationExpr, subquery.OuterTableNames)
			lookupAttempts = clampRows(float64(tableRows) * localFilter / float64(rowsPerGroup))
			scanEvaluations = clampRows(float64(tableRows) / float64(rowsPerGroup))
			costRows = lookupAttempts
			details["groups_examined"] = scanEvaluations
		}
		details["distinct_rows"] = lookupAttempts
		looseScanCost := indexReadCost + float64(scanEvaluations)*model.RowEvaluateCost
		total := looseScanCost + float64(lookupAttempts)*probeCost
		treeHeight := 1
		if innerIndex.Statistics != nil && innerIndex.Statistics.TreeHeight > 0 {
			treeHeight = innerIndex.Statistics.TreeHeight
		}
		startup := float64(treeHeight)*model.MemoryBlockReadCost + probeCost
		if work != nil {
			startup = math.Min(startup, total)
		}
		candidate := &PlanNode{
			Operator: PlanLooseScan,
			Children: []*PlanNode{
				{
					Operator: PlanIndexScan, TotalCost: looseScanCost, RunCost: looseScanCost,
					OutputRows: lookupAttempts, CostRows: lookupAttempts, RowsExamined: tableRows,
					UsedIndexes: []IndexRef{{Relation: innerTable.Relation, Table: innerTable.RealName, Name: innerIndex.Name}},
					Details: boundAccessDetails(map[string]any{
						"database": innerTable.Relation.Database, "table": innerTable.RealName, "alias": innerTable.Alias,
						"index_used": innerIndex.Name, "access_method": "index", "loosescan": true,
					}, innerTable.Node),
					Pipeline: true,
				},
				// Record one probe; the parent already charges it once per distinct key.
				{
					Operator: PlanParameterizedLookup, StartupCost: model.IOBlockReadCost,
					RunCost: lookupCPU, TotalCost: probeCost,
					OutputRows: 1, CostRows: 1, RowsExamined: 1,
					Properties:  PhysicalProperties{ParameterizedBy: append([]string(nil), paramBy...)},
					UsedIndexes: []IndexRef{{Relation: outerTable.Relation, Table: outerTable.RealName, Name: outerIndex.Name}},
					Details: boundAccessDetails(map[string]any{
						"database": outerTable.Relation.Database, "table": outerTable.RealName, "alias": outerTable.Alias,
						"index_used": outerIndex.Name, "access_method": string(lookupMethod), "matched_prefix": len(paramBy), "rows_per_lookup": int64(1),
					}, outerTable.Node),
					Pipeline: true,
				},
			},
			StartupCost: startup, RunCost: math.Max(total-startup, 0), TotalCost: total,
			OutputRows: outer.OutputRows, CostRows: costRows,
			RowsExamined: clampRows(float64(tableRows) + float64(lookupAttempts)),
			UsedIndexes: []IndexRef{
				{Relation: innerTable.Relation, Table: innerTable.RealName, Name: innerIndex.Name},
				{Relation: outerTable.Relation, Table: outerTable.RealName, Name: outerIndex.Name},
			},
			Details:  details,
			Pipeline: true,
		}
		if bestPlan == nil || preferLooseScanCandidate(candidate, innerIndex, bestPlan, bestIndex) {
			bestPlan, bestIndex = candidate, innerIndex
		}
	}
	return bestPlan
}

// buildChainLooseScan drives a multi-level merged positive-EXISTS nest (len >= 3)
// from an ordered covering index on R_1 (owner of the outermost semijoin inner
// expressions). Remaining deeper inner relations are probed via FirstMatch; a
// group is skipped only after such a witness probe succeeds, and surviving
// groups probe R_0 via full clustered PK eq_ref.
func (b *InternalWhatIfBackend) buildChainLooseScan(nest []semiJoinRelation, outer *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	depthBudget := options.MaxExistenceProbeDepth
	if depthBudget <= 0 {
		depthBudget = maxExistenceProbeDepth
	}
	if len(nest) < 3 || len(nest)-1 > depthBudget || !flattenedChainSupportsClusteredInnoDB(nest) {
		return nil
	}
	owner, first := nest[0], nest[1]
	parent, driver, info := owner.table, first.table, first.info
	tail := first.next
	reverse, _, ok := nestedDriverReversePredicates(owner.next, parent, driver, owner.info, info)
	if !ok {
		return nil
	}
	resolved, err := resolveLogicalTableIndexes(design, driver, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	paths := enumerateAccessPathsWithCache(b.DBCtx, resolved.Indexes, driver.Node, TableInfoMap{TableInfos: b.TableInfos},
		&AccessPathOptions{WholeQueryCost: true, RequireIndex: resolved.Force}, b.SampleMatchCache())
	// Bind constants from either side before discarding any group. The
	// remaining equalities must be handled by full-width, consecutive key
	// parts on this exact relation occurrence (sql_planner.cc:1618-1758).
	fixed := fixedOrderColumns(driver.Node, info)
	if fixed == nil {
		fixed = make(map[string]bool)
	}
	outerBindings := existenceParentTypedBindings(parent, owner.info)
	var derived []string
	wanted := make(map[string]bool)
	for _, eq := range reverse {
		col := eq.Left.Column
		if v, bound := outerBindings[eq.Right.Column]; bound && !fixed[col] {
			fixed[col] = true
			if v.Kind == TypedConstInt {
				derived = append(derived, fmt.Sprintf("%s.%s = %d", driver.Alias, col, v.IntVal))
			} else {
				derived = append(derived, fmt.Sprintf("%s.%s = '%s'", driver.Alias, col, v.StrVal))
			}
		}
		if !fixed[col] {
			wanted[col] = true
		}
	}
	witnesses := flattenedLeafRows(first)
	if witnesses <= 0 {
		return nil
	}
	var model *costModel
	var lookup, probePlan, best *PlanNode
	for _, path := range paths {
		if len(path.UsedIndexes) != 1 || path.RowsExamined <= 0 || len(path.indexes) != 1 {
			continue
		}
		key := path.indexes[0]
		prefix := handledLooseScanPrefix(key, info, fixed, wanted)
		if prefix == 0 || !coversLooseScanDriver(first, key, reverse) {
			continue
		}
		switch path.AccessMethod {
		case AccessMethodIndexScan, AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef:
		default:
			continue
		}
		if probePlan == nil {
			probe := b.buildExistenceProbe(tail, driver, design, options, len(nest)-2)
			if probe == nil {
				return nil
			}
			probePlan = probe.plan()
			costCtx := NewCostContext(b.DBCtx)
			costCtx.wholeQueryCost = options.WholeQueryCost
			model = costCtx.Cost
			lookup = buildReverseClusteredPKLookup(costCtx, parent, owner.info, reverse, owner.local, 0, false, design, options)
			if lookup == nil {
				return nil
			}
		}
		pathWitnesses := minInt64(witnesses, path.RowsExamined)
		scan := path.PlanNode(logicalRelationKey(driver), driver.RealName, driver.Alias)
		boundAccessDetails(scan.Details, driver.Node)
		scan.CostRows, scan.OutputRows = pathWitnesses, pathWitnesses
		scan.Details["local_predicates"] = append(slices.Clone(first.local), derived...)
		scan.RunCost += float64(path.RowsExamined) * float64(len(derived)) * model.RowEvaluateCost
		scan.TotalCost = scan.StartupCost + scan.RunCost
		// Do not assume that the first row of a key has a matching detail.
		// Charge the probe for every possible driver row. The unfiltered
		// prefix NDV caps how many groups can reach the outer PK lookup.
		groups := pathWitnesses
		if stats := key.GetStatistics(); stats != nil && prefix <= len(stats.PrefixCardinalities) && stats.PrefixCardinalities[prefix-1] > 0 {
			groups = minInt64(groups, stats.PrefixCardinalities[prefix-1])
		}
		group := buildNestedLoopPlan(scan, probePlan, groups, groups, tail.Correlations)
		group.Operator = PlanLooseScan
		group.Details["strategy"] = "LOOSE_SCAN"
		group.Details["group_key"] = slices.Clone(key.ColumnsL[:prefix])
		group.Details["driving_table"] = driver.Alias
		group.Details["witness_probes_upper_estimate"] = pathWitnesses
		group.Details["lookup_attempts_estimate"] = groups
		group.Details["lookup_estimate_basis"] = "suffix_row_marginal"
		group.RunCost += float64(pathWitnesses) * model.KeyCompareCost
		group.TotalCost = group.StartupCost + group.RunCost
		plan := buildNestedLoopPlan(group, lookup, outer.OutputRows, minInt64(groups, planCostRows(outer)), reverse)
		// Only equality-linked, ordered driver columns establish order for
		// this outer occurrence. An unrelated field in the outer ORDER BY
		// still needs a sort, even when every driver row has an index order.
		plan.Properties.Ordering = nil
		if indexAllowedForScope(design, driver.Node, IndexScopeOrderBy, options.PlanConstraints, key.Name) {
			for i, column := range key.ColumnsL {
				if fixed[column] {
					continue
				}
				part := key.PartOrder(i)
				if part.Direction == "" || part.Unordered || !info.IndexPartCoversValue(key, i) {
					break
				}
				link := slices.IndexFunc(reverse, func(p LogicalJoinPredicate) bool { return p.Left.Column == column })
				if link < 0 {
					break
				}
				plan.Properties.Ordering = append(plan.Properties.Ordering, OrderKey{Table: VirtualRelationKey(parent.Node), Column: reverse[link].Right.Column, Direction: part.Direction})
			}
		}
		best = cheapestPlanNode(best, plan)
	}
	return best
}

// estimateCorrelatedLooseScanWork validates whether a single-level correlated
// EXISTS subquery qualifies for an inverted semi-join access path (LooseScan
// or single-level ReverseWitnessWeedout driven by the subquery leaf table),
// and extracts the validated parameters into correlatedLooseScanWork.
func (b *InternalWhatIfBackend) estimateCorrelatedLooseScanWork(query *LogicalQuery,
	subquery *LogicalSubquery) *correlatedLooseScanWork {
	parent, parentOK := simpleExistsSelect(query)
	child, childOK := simpleExistsSelect(subquery.Query)
	if !parentOK || !childOK || child.Limit != nil || len(query.Subqueries) != 1 ||
		len(subquery.Query.Subqueries) != 0 || !isPositiveExistsConjunct(parent.Where, subquery) ||
		len(subquery.Correlations) == 0 {
		return nil
	}
	inner, outer := subquery.Query.Tables[0], query.Tables[0]
	if !existenceCorrelationsBelongTo(child.Where, inner, outer) {
		return nil
	}

	innerInfo, outerInfo := b.tableInfoForLogical(inner), b.tableInfoForLogical(outer)
	if !tableSupportsClusteredIdentity(innerInfo) || !tableSupportsClusteredIdentity(outerInfo) {
		return nil
	}

	// Deduplicate correlation equality predicates and verify type/collation/non-null
	// compatibility via CheckCorrelationCompatibility.
	innerToOuter := make(map[string]string, len(subquery.Correlations))
	outerToInner := make(map[string]string, len(subquery.Correlations))
	correlations := make([]LogicalJoinPredicate, 0, len(subquery.Correlations))
	for _, corr := range subquery.Correlations {
		if corr.Op != parser.OpEQ || corr.Left.TableID != inner.ID ||
			corr.Left.Column == "" || corr.Right.Column == "" {
			return nil
		}
		if prevOuter, exists := innerToOuter[corr.Left.Column]; exists {
			if prevOuter != corr.Right.Column {
				return nil
			}
			continue
		}
		if prevInner, exists := outerToInner[corr.Right.Column]; exists && prevInner != corr.Left.Column {
			return nil
		}
		left, right := innerInfo.GetColumn(corr.Left.Column), outerInfo.GetColumn(corr.Right.Column)
		compat := CheckCorrelationCompatibility(left, right, corr.Op)
		if !compat.IndexRefUsable || !compat.IndexEqRefUnique || compat.HasNullableSide {
			return nil
		}
		innerToOuter[corr.Left.Column] = corr.Right.Column
		outerToInner[corr.Right.Column] = corr.Left.Column
		correlations = append(correlations, corr)
	}
	if len(correlations) == 0 {
		return nil
	}

	dnf := inner.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	for _, other := range dnf.Conjuncts[0].OtherConditions.Data() {
		if !subquery.Query.redundantExistsExprs[other] {
			return nil
		}
	}

	var suffix *explain.OpCondition
	var suffixIntVal int64
	var suffixStrVal string
	var suffixIsString bool
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil {
			return nil
		}
		if condition.Value == nil {
			if condition.Code != explain.OpConditionCodeEq {
				return nil
			}
			eq, ok := condition.Expr.(*parser.BinaryOperationExpr)
			if !ok || eq.Op != parser.OpEQ {
				return nil
			}
			leftCol, rightCol := parser.ExtractColumn(eq.L), parser.ExtractColumn(eq.R)
			matchesKey := (existenceColumnBelongsTo(leftCol, inner) && existenceColumnBelongsTo(rightCol, outer) &&
				innerToOuter[leftCol.Name.L] == rightCol.Name.L) ||
				(existenceColumnBelongsTo(rightCol, inner) && existenceColumnBelongsTo(leftCol, outer) &&
					innerToOuter[rightCol.Name.L] == leftCol.Name.L)
			if !matchesKey {
				return nil
			}
			continue
		}
		if condition.Code != explain.OpConditionCodeEq || innerToOuter[condition.ColumnL] != "" {
			return nil
		}
		column := innerInfo.GetColumn(condition.ColumnL)
		if column == nil {
			return nil
		}
		switch column.DataTypeClass {
		case db.ColumnDataTypeInt:
			if !fixedOrderKeyValue(innerInfo, condition.ColumnL, condition.Value) {
				return nil
			}
			val, ok := exactSignedIntValue(condition.Value)
			if !ok {
				return nil
			}
			if suffix != nil {
				if suffixIsString || condition.ColumnL != suffix.ColumnL || val != suffixIntVal {
					return nil
				}
				continue
			}
			suffix = condition
			suffixIntVal = val
		case db.ColumnDataTypeString:
			strVal, ok := condition.Value.(string)
			if !ok {
				return nil
			}
			if _, known := existenceLocalEqualityFrequency(innerInfo, condition); !known {
				return nil
			}
			if suffix != nil {
				if !suffixIsString || condition.ColumnL != suffix.ColumnL || strVal != suffixStrVal {
					return nil
				}
				continue
			}
			suffix = condition
			suffixStrVal = strVal
			suffixIsString = true
		default:
			return nil
		}
	}

	residuals, supported := looseScanLookupResiduals(parent.Where, subquery.PredicateExpr, outer, query.redundantExistsExprs)
	if suffix == nil || !supported {
		return nil
	}

	return &correlatedLooseScanWork{
		correlations:    correlations,
		suffix:          suffix,
		lookupResiduals: residuals,
		parentRows:      outerInfo.GetTableRows(),
	}
}

// looseScanLookupResiduals counts scalar outer WHERE predicates evaluable
// during an inverted clustered-key eq_ref fetch. Equalities to an ancestor are
// evaluated by the enclosing correlated plan.
func looseScanLookupResiduals(expr, exists parser.ExprNode, table *LogicalTable, redundant map[parser.ExprNode]bool) (int, bool) {
	if expr == exists || redundant[expr] {
		return 0, true
	}
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return looseScanLookupResiduals(e.Expr, exists, table, redundant)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			left, leftOK := looseScanLookupResiduals(e.L, exists, table, redundant)
			right, rightOK := looseScanLookupResiduals(e.R, exists, table, redundant)
			return left + right, leftOK && rightOK
		}
		switch e.Op {
		case parser.OpEQ, parser.OpNE, parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
			left, leftColumn := e.L.(*parser.ColumnNameExpr)
			right, rightColumn := e.R.(*parser.ColumnNameExpr)
			localLeft := leftColumn && existenceColumnBelongsTo(left.Name, table)
			localRight := rightColumn && existenceColumnBelongsTo(right.Name, table)
			_, leftLiteral := e.L.(*parser.ValueExpr)
			_, rightLiteral := e.R.(*parser.ValueExpr)
			if localLeft && (rightLiteral || localRight) || localRight && leftLiteral {
				return 1, true
			}
			if e.Op == parser.OpEQ && leftColumn && rightColumn && localLeft != localRight {
				return 0, true
			}
		}
	}
	return 0, false
}

// coversLooseScanDriver verifies that an ordered index on the LooseScan driver
// relation covers every projected column, upward correlation column, and
// downward correlation column needed without clustered fetches.
func coversLooseScanDriver(driver semiJoinRelation, index *db.VirtualIndex, reverse []LogicalJoinPredicate) bool {
	info, table := driver.info, driver.table
	if !isCoveringIndex(table.Node, index, info) {
		return false
	}
	covers := func(name string) bool {
		col := info.GetColumn(name)
		return col != nil && (col.PrimaryKey || info.IndexPartCoversValue(index, slices.Index(index.ColumnsL, name)))
	}
	if table.Node.AllColumns != nil {
		for _, name := range table.Node.AllColumns.Items() {
			if !covers(name) {
				return false
			}
		}
	}
	for _, p := range reverse {
		if !covers(p.Left.Column) {
			return false
		}
	}
	for _, p := range driver.next.Correlations {
		_, outer, ok := splitInnerOuterCorrelation(p)
		if !ok || !covers(outer.Column) {
			return false
		}
	}
	return true
}

// handledLooseScanPrefix checks whether index provides a full-width ordered
// prefix covering all wanted sj_inner_expr columns (allowing only fixed
// constant columns to precede or interleave).
func handledLooseScanPrefix(index *db.VirtualIndex, info *db.TableInfo, fixed, wanted map[string]bool) int {
	if index == nil || len(wanted) == 0 || index.PartOrder(0).Unordered {
		return 0
	}
	seen := make(map[string]bool)
	for i, column := range index.ColumnsL {
		if index.PartOrder(i).Unordered || !info.IndexPartCoversValue(index, i) {
			return 0
		}
		if wanted[column] {
			seen[column] = true
		} else if !fixed[column] {
			return 0
		}
		if len(seen) == len(wanted) {
			return i + 1
		}
	}
	return 0
}

func preferLooseScanCandidate(candidate *PlanNode, index *db.VirtualIndex, best *PlanNode, bestIndex *db.VirtualIndex) bool {
	if candidate.TotalCost != best.TotalCost {
		return candidate.TotalCost < best.TotalCost
	}
	if candidate.StartupCost != best.StartupCost {
		return candidate.StartupCost < best.StartupCost
	}
	if index.Exist != bestIndex.Exist {
		return index.Exist
	}
	return index.Name < bestIndex.Name
}

func preferLooseScanOuterIndex(candidate, best *db.VirtualIndex) bool {
	if candidate.IsPrimary != best.IsPrimary {
		return candidate.IsPrimary
	}
	if len(candidate.ColumnsL) != len(best.ColumnsL) {
		return len(candidate.ColumnsL) < len(best.ColumnsL)
	}
	if candidate.Exist != best.Exist {
		return candidate.Exist
	}
	return candidate.Name < best.Name
}
