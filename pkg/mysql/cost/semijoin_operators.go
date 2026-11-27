package cost

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// mergedExistsPlans holds all physical reverse-driver semijoin candidates
// enumerated for a validated positive-EXISTS subquery: leaf-driven
// ReverseWitnessWeedout, LooseScan, and intermediate-driven
// ReverseWitnessWeedout+FirstMatch.
type mergedExistsPlans struct {
	weedout           *PlanNode
	loose             *PlanNode
	intermediate      *PlanNode
	intermediateConf  float64
	intermediateWarns []string
}

// semiJoinRelation captures one validated relation occurrence inside a
// single-table-per-level positive-EXISTS chain R_0 ⋉ R_1 ⋉ ... ⋉ R_{k-1}.
type semiJoinRelation struct {
	block *LogicalQuery
	table *LogicalTable
	info  *db.TableInfo
	local []string
	next  *LogicalSubquery
}

// reverseWeedoutSpec describes the inputs to the unified DuplicateWeedout
// operator wrapper shared across single-level, flattened-chain, intermediate,
// and multi-table INNER JOIN outer reverse-driver plans.
type reverseWeedoutSpec struct {
	child                *PlanNode
	outer                *PlanNode
	location             string
	drivingTable         string
	rowIdentity          []string
	keyBytes             uint64
	inputRows            int64
	observed             *ScopedObservedEvidence
	multiTableOuter      bool
	distinctBoundDetailK string // "lookup_output_upper_estimate" or "distinct_rows_upper_bound"
}

// buildUnifiedSemiJoinReversePlans is the Phase 3 unified entry point for all
// reverse-driver semijoin strategies (ReverseWitnessWeedout + LooseScan) built
// from a structured SemiJoinScope.
//
// Invariants enforced by SemiJoinScope:
//   - SemiJoinAnti (NOT EXISTS / NOT IN) NEVER enables LooseScan or DuplicateWeedout.
//   - Outer queries with LEFT/RIGHT JOIN (OuterRowID.Valid == false) NEVER enable
//     reverse DuplicateWeedout or LooseScan.
//   - Single-table outer queries enumerate unified ReverseWitnessWeedout (single-level
//     detail, leaf-driven chain, intermediate-driven chain) and unified LooseScan
//     (single-level and multi-level chain).
//   - Multi-table INNER JOIN outer queries with valid composite OuterRowIdentity
//     enumerate leaf-driven ReverseWitnessWeedout keyed by the full composite
//     OuterRowIdentity (preserving row multiplicity of every outer table instance).
func (b *InternalWhatIfBackend) buildUnifiedSemiJoinReversePlans(ctx context.Context, query *LogicalQuery,
	target *LogicalSubquery, outer, innerDetail *PlanNode, design *PhysicalDesign,
	options OptimizeOptions, observed *ScopedObservedEvidence) mergedExistsPlans {
	var plans mergedExistsPlans
	if !options.WholeQueryCost || outer == nil || query == nil || target == nil {
		return plans
	}
	scope := b.buildSemiJoinScope(query, outer, target, design, options)
	if scope == nil || scope.RootEdge == nil || scope.RootEdge.Polarity == SemiJoinAnti {
		return plans
	}
	var nest []semiJoinRelation
	if len(query.Tables) == 1 && (outer.Operator == PlanIndexScan || outer.Operator == PlanTableScan) {
		nest = b.mergedExistsRelationsForSubquery(query, target)
	}
	plans.weedout, plans.intermediate, plans.intermediateConf, plans.intermediateWarns =
		b.buildUnifiedReverseWitnessWeedout(ctx, scope, nest, outer, innerDetail, design, options, observed)
	plans.loose = b.buildUnifiedLooseScan(scope, nest, outer, design, options)
	return plans
}

// buildUnifiedReverseWitnessWeedout is the single unified ReverseWitnessWeedout
// operator covering all legal positive-EXISTS reverse-driver topologies:
//  1. Multi-table INNER JOIN outer with composite OuterRowIdentity.
//  2. Single-table outer with pre-priced single-level detail scan (supporting
//     outer scalar comparison residuals).
//  3. Single-table outer flattened chain (len >= 2) driven from leaf R_{k-1}.
//  4. Single-table outer flattened chain (len >= 3) driven from intermediate
//     relation R_d (1 <= d <= k-2) with upward PK eq_ref + downward FirstMatch.
func (b *InternalWhatIfBackend) buildUnifiedReverseWitnessWeedout(ctx context.Context,
	scope *SemiJoinScope, nest []semiJoinRelation, outer, innerDetail *PlanNode,
	design *PhysicalDesign, options OptimizeOptions, observed *ScopedObservedEvidence) (*PlanNode, *PlanNode, float64, []string) {
	if scope == nil || scope.RootEdge == nil || scope.OuterQuery == nil || outer == nil ||
		scope.RootEdge.Polarity == SemiJoinAnti || scope.RootEdge.AllowedStrategies&db.SemijoinWeedout == 0 {
		return nil, nil, 0, nil
	}
	if len(scope.OuterQuery.Tables) > 1 {
		if !scope.OuterRowID.Valid {
			return nil, nil, 0, nil
		}
		return b.buildMultiTableInnerJoinReverseWeedout(ctx, scope, design, options), nil, 0, nil
	}
	var weedout *PlanNode
	if innerDetail != nil {
		weedout = b.buildSingleLevelDetailWeedout(scope.OuterQuery, outer, innerDetail, scope.RootEdge.ChildSubquery, design, options)
	}
	var intermediate *PlanNode
	var intermediateConf float64
	var intermediateWarns []string
	if len(nest) >= 2 && scope.OuterRowID.Valid {
		weedout = cheapestPlanNode(weedout, b.buildChainLeafWeedout(ctx, nest, outer, design, options, observed))
		if len(nest) >= 3 {
			intermediate, intermediateConf, intermediateWarns =
				b.buildChainIntermediateWeedout(ctx, scope.OuterQuery, nest, outer, design, options, observed)
		}
	}
	return weedout, intermediate, intermediateConf, intermediateWarns
}

// buildSingleLevelDetailWeedout drives a 2-table positive EXISTS semijoin from
// a pre-priced leaf index scan (detail) into the outer clustered PK via eq_ref,
// deduplicating surviving outer rows with DuplicateWeedout.
func (b *InternalWhatIfBackend) buildSingleLevelDetailWeedout(query *LogicalQuery, outer, detail *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if !options.WholeQueryCost || detail == nil || outer == nil || detail.Operator != PlanIndexScan ||
		len(detail.UsedIndexes) != 1 || detail.RowsExamined <= 0 {
		return nil
	}
	switch detail.Details["access_method"] {
	case string(AccessMethodIndexEqRef), string(AccessMethodIndexRef), string(AccessMethodIndexRangeScan):
	default:
		return nil
	}
	work := b.estimateCorrelatedLooseScanWork(query, subquery)
	if work == nil || !b.allowsExistsStrategy(query, subquery, db.SemijoinWeedout) {
		return nil
	}
	parent, leaf := query.Tables[0], subquery.Query.Tables[0]
	parentInfo, info := b.tableInfoForLogical(parent), b.tableInfoForLogical(leaf)
	indexes, err := resolveLogicalTableIndexes(design, leaf, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	matched := false
	for _, index := range indexes.Indexes {
		if index != nil && index.Name == detail.UsedIndexes[0].Name && len(index.ColumnsL) > 0 &&
			index.ColumnsL[0] == work.suffix.ColumnL && info.IndexPartCoversValue(index, 0) {
			matched = true
			break
		}
	}
	if !matched {
		return nil
	}
	reverse, identity, ok := nestedDriverReversePredicates(subquery, parent, leaf, parentInfo, info)
	if !ok {
		return nil
	}
	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	lookup := buildReverseClusteredPKLookup(costCtx, parent, parentInfo, reverse, nil, work.lookupResiduals, true, design, options)
	if lookup == nil {
		return nil
	}
	probes := detail.RowsExamined
	driver := *detail
	driver.CostRows = probes
	joined := buildNestedLoopPlan(&driver, lookup, probes, probes, reverse)
	return b.buildReverseWeedoutNode(costCtx.Cost, reverseWeedoutSpec{
		child:                joined,
		outer:                outer,
		location:             subquery.Location,
		drivingTable:         leaf.Alias,
		rowIdentity:          identity,
		keyBytes:             weedoutRowIDWidth(parentInfo, parent, design),
		inputRows:            probes,
		distinctBoundDetailK: "lookup_output_upper_estimate",
	})
}

// buildChainLeafWeedout drives a merged positive-EXISTS chain (len >= 2) from
// the leaf relation R_{k-1}, walking upward via full clustered PK eq_ref
// lookups to R_0 and deduplicating on R_0's primary key.
func (b *InternalWhatIfBackend) buildChainLeafWeedout(ctx context.Context, nest []semiJoinRelation,
	outer *PlanNode, design *PhysicalDesign, options OptimizeOptions, observed *ScopedObservedEvidence) *PlanNode {
	if len(nest) < 2 || !flattenedChainSupportsClusteredInnoDB(nest) {
		return nil
	}
	leaf := nest[len(nest)-1]
	base, err := b.estimateJoinBaseTable(ctx, leaf.table, design, nil, options)
	if err != nil || base == nil || base.plan == nil || base.plan.Operator == PlanValues {
		return nil
	}
	witnesses := flattenedLeafRows(leaf)
	if witnesses <= 0 {
		return nil
	}
	access := base.plan
	if access.RowsExamined <= 0 {
		return nil
	}
	if access.RowsExamined < witnesses {
		// The base access path consumes only local conjunctive predicates on
		// leaf; a tighter index estimate (for example from a composite prefix
		// or joint sample dive) tightens the single-column marginal bound.
		witnesses = access.RowsExamined
	}
	driver := *access
	driver.CostRows, driver.OutputRows = witnesses, witnesses
	driver.Details = cloneAccessPathDetails(driver.Details)
	driver.Details["local_predicates"] = leaf.local
	joined := &driver
	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	var identity []string
	for i := len(nest) - 2; i >= 0; i-- {
		parent, child := nest[i], nest[i+1]
		reverse, pk, ok := nestedDriverReversePredicates(parent.next, parent.table, child.table, parent.info, child.info)
		if !ok {
			return nil
		}
		lookup := buildReverseClusteredPKLookup(costCtx, parent.table, parent.info, reverse, parent.local, 0, false, design, options)
		if lookup == nil {
			return nil
		}
		joined = buildNestedLoopPlan(joined, lookup, witnesses, witnesses, reverse)
		identity = pk
	}
	return b.buildReverseWeedoutNode(costCtx.Cost, reverseWeedoutSpec{
		child:                joined,
		outer:                outer,
		location:             "WHERE",
		drivingTable:         leaf.table.Alias,
		rowIdentity:          identity,
		keyBytes:             weedoutRowIDWidth(nest[0].info, nest[0].table, design),
		inputRows:            witnesses,
		observed:             observed,
		distinctBoundDetailK: "lookup_output_upper_estimate",
	})
}

// buildChainIntermediateWeedout enumerates intermediate-relation drivers R_d
// (1 <= d <= k-2) for a positive-EXISTS chain R_0 ⋉ ... ⋉ R_{k-1}, walking
// upward via full-PK eq_ref lookups to R_0, probing downward via FirstMatch,
// and deduplicating on R_0's primary key.
func (b *InternalWhatIfBackend) buildChainIntermediateWeedout(ctx context.Context, query *LogicalQuery,
	nest []semiJoinRelation, outer *PlanNode, design *PhysicalDesign, options OptimizeOptions,
	observed *ScopedObservedEvidence) (*PlanNode, float64, []string) {
	if len(nest) < 3 || outer == nil || (outer.Operator != PlanTableScan && outer.Operator != PlanIndexScan) {
		return nil, 0, nil
	}
	if !b.allowsExistsStrategy(nest[0].block, nest[0].next, db.SemijoinWeedout) {
		return nil, 0, nil
	}
	reverseEdges := make([][]LogicalJoinPredicate, 0, len(nest)-2)
	var outerIdentity []string
	for i := 0; i < len(nest)-2; i++ {
		if i > 0 && !b.allowsExistsStrategy(nest[i].block, nest[i].next, db.SemijoinWeedout) {
			break
		}
		rev, pk, ok := nestedDriverReversePredicates(nest[i].next, nest[i].table, nest[i+1].table, nest[i].info, nest[i+1].info)
		if !ok {
			break
		}
		if i == 0 {
			outerIdentity = pk
		}
		reverseEdges = append(reverseEdges, rev)
	}
	maxDriver := len(reverseEdges)
	if maxDriver < 1 {
		return nil, 0, nil
	}
	// Propagate fixed typed equality constants (int, string, temporal, decimal)
	// down the equality-linked chain from nest[0] to each candidate driver level d in [1, maxDriver].
	propagatedInt := make([]map[string]int64, maxDriver+1)
	propagatedTyped := make([]map[string]TypedConstant, maxDriver+1)
	unlocalPropagated := make([]map[string]TypedConstant, maxDriver+1)
	propagatedInt[0] = existenceParentBindings(nest[0].table)
	propagatedTyped[0] = existenceParentTypedBindings(nest[0].table, nest[0].info)
	for i := 0; i < maxDriver; i++ {
		localInt := existenceParentBindings(nest[i+1].table)
		mergedInt := make(map[string]int64, len(localInt)+len(reverseEdges[i]))
		for col, val := range localInt {
			mergedInt[col] = val
		}
		localTyped := existenceParentTypedBindings(nest[i+1].table, nest[i+1].info)
		mergedTyped := make(map[string]TypedConstant, len(localTyped)+len(reverseEdges[i]))
		for col, val := range localTyped {
			mergedTyped[col] = val
		}
		unlocal := make(map[string]TypedConstant)
		conflict := false
		for _, p := range reverseEdges[i] {
			value, fixed := propagatedTyped[i][p.Right.Column]
			if !fixed {
				continue
			}
			if existing, ok := mergedTyped[p.Left.Column]; ok {
				if !existing.Equal(value) {
					conflict = true
					break
				}
				continue
			}
			mergedTyped[p.Left.Column] = value
			unlocal[p.Left.Column] = value
			if value.Kind == TypedConstInt {
				mergedInt[p.Left.Column] = value.IntVal
			}
		}
		if conflict {
			maxDriver = i
			break
		}
		propagatedInt[i+1] = mergedInt
		propagatedTyped[i+1] = mergedTyped
		unlocalPropagated[i+1] = unlocal
	}
	if maxDriver < 1 {
		return nil, 0, nil
	}
	depthBudget := options.MaxExistenceProbeDepth
	if depthBudget <= 0 {
		depthBudget = maxExistenceProbeDepth
	}
	var best *PlanNode
	var bestConf float64
	var bestWarns []string
	for d := 1; d <= maxDriver; d++ {
		if ctx.Err() != nil {
			return nil, 0, nil
		}
		downDepth := len(nest) - 1 - d
		if downDepth > depthBudget {
			continue
		}
		downEligible := true
		for j := d; j < len(nest)-1; j++ {
			if !b.allowsExistsStrategy(nest[j].block, nest[j].next, db.SemijoinFirstMatch) {
				downEligible = false
				break
			}
		}
		if !downEligible {
			continue
		}
		cand, conf, warns := b.buildChainIntermediateWeedoutAt(
			ctx, nest, d, outer, reverseEdges[:d], outerIdentity,
			propagatedInt[d], propagatedTyped[d], unlocalPropagated[d], design, options, observed,
		)
		if cand != nil && (best == nil || cand.TotalCost < best.TotalCost) {
			best, bestConf, bestWarns = cand, conf, warns
		}
	}
	return best, bestConf, bestWarns
}

func (b *InternalWhatIfBackend) buildChainIntermediateWeedoutAt(ctx context.Context, nest []semiJoinRelation, d int,
	outer *PlanNode, reverseEdges [][]LogicalJoinPredicate, outerIdentity []string,
	driverBindings map[string]int64, driverTypedBindings, unlocalPropagated map[string]TypedConstant, design *PhysicalDesign, options OptimizeOptions,
	observed *ScopedObservedEvidence) (*PlanNode, float64, []string) {
	driverRel := nest[d]
	outerRel := nest[0]
	driver, err := b.estimateJoinBaseTable(ctx, driverRel.table, design, nil, options)
	if err != nil || driver == nil || driver.plan == nil || planCostRows(driver.plan) <= 0 {
		return nil, 0, nil
	}
	upwardLookups := make([]*PlanNode, d)
	confidence := minFloat(driver.confidence, 0.65)
	var warnings []string
	for i := d - 1; i >= 0; i-- {
		basePlan := outer
		if i > 0 {
			baseEst, err := b.estimateJoinBaseTable(ctx, nest[i].table, design, nil, options)
			if err != nil || baseEst == nil || baseEst.plan == nil {
				return nil, 0, nil
			}
			basePlan = baseEst.plan
			confidence = minFloat(confidence, baseEst.confidence)
			warnings = append(warnings, baseEst.warnings...)
		}
		lookup, lConf, lWarns := b.parameterizedLookupPlan(nest[i].table, reverseEdges[i], design, basePlan, options)
		if lookup == nil || len(lookup.Children) != 0 || lookup.Details["access_method"] != string(AccessMethodIndexEqRef) {
			return nil, 0, nil
		}
		upwardLookups[i] = lookup
		confidence = minFloat(confidence, lConf)
		warnings = append(warnings, lWarns...)
	}
	downDepth := len(nest) - 1 - d
	downProbe, _ := b.buildBoundExistenceProbeTyped(
		driverRel.next, driverRel.table, driverRel.block.redundantExistsExprs, true,
		design, options, downDepth, driverBindings, driverTypedBindings,
	)
	if downProbe == nil || downProbe.hit <= 0 {
		return nil, 0, nil
	}

	// At most one ancestor row matches a complete non-null primary key. Neither
	// membership of that key nor agreement of the remaining columns follows
	// from uniqueness. Charge a downward probe for every locally qualifying
	// driver row unless an ancestor fixed equality is also known on the driver.
	// Applying each marginal as a cap avoids assuming independence.
	driverRows := planCostRows(driver.plan)
	supplied := driverRows
	if len(unlocalPropagated) > 0 {
		cols := make([]string, 0, len(unlocalPropagated))
		for col := range unlocalPropagated {
			cols = append(cols, col)
		}
		sort.Strings(cols)
		for _, col := range cols {
			frequency, known := existenceTypedConstantFrequencyWithCache(driverRel.info, col, unlocalPropagated[col], b.SampleMatchCache())
			if !known || frequency <= 0 {
				return nil, 0, nil
			}
			supplied = minInt64(supplied, clampRows(float64(driverRel.info.GetTableRows())*frequency))
		}
	}
	useObserved := observed != nil && observed.Levels() == len(nest)
	var build *MaterializeBuildCounts
	if bCounts, ok := observed.NestedDriverBuild(nest, d, driver.plan.RowsExamined, downProbe, design); ok {
		build = bCounts
		supplied = build.EligibleRows
		driverRows = max(driverRows, supplied)
	}
	driving := *driver.plan
	driving.Details = cloneAccessPathDetails(driving.Details)
	driving.Details["local_predicates"] = driverRel.local
	if build != nil {
		driving.OutputRows, driving.CostRows = driverRows, driverRows
	}
	costCtx := b.observedCostContext(options)
	model := costCtx.Cost
	joined := &driving
	for i := d - 1; i >= 0; i-- {
		upLookup := upwardLookups[i]
		upLookup.Details["local_predicates"] = nest[i].local
		execs := supplied
		if i == d-1 {
			execs = driverRows
		}
		joined = buildNestedLoopPlan(joined, upLookup, supplied, supplied, reverseEdges[i])
		joined.Details["probe_rows_upper_bound"] = supplied
		checks := float64(execs) * float64(len(reverseEdges[i])+len(nest[i].local)) * model.KeyCompareCost
		joined.TotalCost += checks
		joined.RunCost += checks
	}
	matched := minInt64(supplied, clampRows(float64(driverRel.info.GetTableRows())*downProbe.hit))
	var probeNode *PlanNode
	if build != nil {
		matched = build.MatchingRows
		leafPricing := b.resolveObservedLookupPricing(nest[2].table, downProbe.lookup, design, options)
		readPerExec := observedLookupReadCost(costCtx, leafPricing, supplied, matched, supplied-matched) / float64(maxInt64(supplied, 1))
		lookup := *downProbe.lookup
		lookup.Details = cloneAccessPathDetails(downProbe.lookup.Details)
		lookup.StartupCost = readPerExec
		hitRate := float64(matched) / float64(supplied)
		lookup.RunCost = hitRate * model.RowEvaluateCost
		lookup.TotalCost = lookup.StartupCost + lookup.RunCost
		lookup.OutputRows = int64(math.Round(hitRate))
		lookup.CostRows = lookup.OutputRows
		lookup.RowsExamined = 1
		lookup.Details["local_predicates"] = nest[2].local
		probeNode = &lookup
	} else if downDepth == 1 {
		lookup := *downProbe.lookup
		lookup.Details = cloneAccessPathDetails(downProbe.lookup.Details)
		lookup.Details["local_predicates"] = nest[d+1].local
		probeNode = &lookup
	} else {
		probeNode = downProbe.plan()
	}
	witnesses := buildNestedLoopPlan(joined, probeNode, matched, matched, driverRel.next.Correlations)
	if build == nil && downDepth >= 2 {
		witnesses.RowsExamined = clampRows(float64(joined.RowsExamined) + math.Max(float64(planCostRows(joined)), 1)*downProbe.rowsRead)
	}
	witnesses.Operator = PlanFirstMatch
	witnesses.Details["strategy"] = "FIRST_MATCH"
	witnesses.Details["executions"] = supplied
	if build == nil && downProbe.unconditionedFanout && queryBlockHasExternalBinding(outerRel.block) {
		witnesses.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}
	var obsForWeedout *ScopedObservedEvidence
	if useObserved {
		obsForWeedout = observed
	}
	weedout := b.buildReverseWeedoutNode(model, reverseWeedoutSpec{
		child:                witnesses,
		outer:                outer,
		location:             outerRel.next.Location,
		drivingTable:         driverRel.table.Alias,
		rowIdentity:          outerIdentity,
		keyBytes:             weedoutRowIDWidth(outerRel.info, outerRel.table, design),
		inputRows:            matched,
		observed:             obsForWeedout,
		distinctBoundDetailK: "distinct_rows_upper_bound",
	})
	warnings = append(slices.Clone(warnings), driver.warnings...)
	if build != nil {
		warnings = append(warnings, "nested EXISTS driver bounds leaf probes using same-snapshot build counts and estimates outer lookups separately")
	} else if useObserved {
		warnings = append(warnings, "nested EXISTS driver estimates input work from marginal filter frequencies and uses the observed count of surviving outer identities")
	} else {
		warnings = append(warnings, "nested EXISTS driver uses marginal filter frequencies and an upper estimate of distinct surviving outer rows")
	}
	return weedout, confidence, uniqueCostStrings(warnings)
}

// buildMultiTableInnerJoinReverseWeedout implements Phase 3 multi-table INNER JOIN
// outer ReverseWitnessWeedout:
//
//  1. Drive from a selective single-table positive EXISTS leaf relation.
//  2. Probe the correlated outer parent table via full clustered PK eq_ref.
//  3. Expand remaining outer INNER JOIN tables via connected parameterized index
//     lookups (aborting safely if any outer table lacks an indexed lookup path).
//  4. Deduplicate surviving outer join rows using scope.OuterRowID (composite PK
//     of every multiplicity-contributing outer table instance), guaranteeing that
//     e.g. A(1 row) JOIN B(2 rows) + EXISTS retains both distinct (a.id, b.id) rows.
func (b *InternalWhatIfBackend) buildMultiTableInnerJoinReverseWeedout(ctx context.Context,
	scope *SemiJoinScope, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if scope == nil || scope.OuterQuery == nil || scope.OuterRoot == nil || !scope.OuterRowID.Valid ||
		queryHasOuterJoin(scope.OuterQuery) || len(scope.OuterQuery.Tables) < 2 {
		return nil
	}
	edge := scope.RootEdge
	if edge == nil || edge.Origin != OriginExists || edge.Polarity != SemiJoinPositive ||
		edge.AllowedStrategies&db.SemijoinWeedout == 0 || len(edge.CorrelatedTables) != 1 {
		return nil
	}
	subquery := edge.ChildSubquery
	if subquery == nil || subquery.Query == nil || len(subquery.Query.Tables) != 1 || len(subquery.Query.Subqueries) != 0 {
		return nil
	}
	outerStmt, ok := scope.OuterQuery.Statement.(*parser.SelectStmt)
	if !ok || (outerStmt.SelectStmtOpts != nil && outerStmt.StraightJoin) ||
		!isPositiveExistsConjunct(outerStmt.Where, subquery) {
		return nil
	}
	innerStmt, ok := simpleExistsSelect(subquery.Query)
	if !ok || innerStmt.Limit != nil || innerStmt.OrderBy != nil {
		return nil
	}
	parent := edge.CorrelatedTables[0]
	leaf := subquery.Query.Tables[0]
	parentInfo, leafInfo := b.tableInfoForLogical(parent), b.tableInfoForLogical(leaf)
	if !tableSupportsClusteredIdentity(parentInfo) || !tableSupportsClusteredIdentity(leafInfo) ||
		!leafInfo.HasStats() || leafInfo.GetTableRows() <= 0 || !parentInfo.HasStats() || parentInfo.GetTableRows() <= 0 {
		return nil
	}
	if !existenceCorrelationsBelongTo(subquery.CorrelationExpr, leaf, parent) {
		return nil
	}
	leafLocal, ok := nestedDriverLocalChecksWithRedundant(leaf, leafInfo, innerStmt, nil, parent, subquery.Query.redundantExistsExprs)
	if !ok || countConjuncts(innerStmt.Where) != len(subquery.Correlations)+len(leafLocal)+len(subquery.Query.redundantExistsExprs) {
		return nil
	}
	reverse, _, ok := nestedDriverReversePredicates(subquery, parent, leaf, parentInfo, leafInfo)
	if !ok {
		return nil
	}

	leafBase, err := b.estimateJoinBaseTable(ctx, leaf, design, nil, options)
	if err != nil || leafBase == nil || leafBase.plan == nil || leafBase.plan.Operator == PlanValues || leafBase.plan.RowsExamined <= 0 {
		return nil
	}
	leafRel := semiJoinRelation{block: subquery.Query, table: leaf, info: leafInfo, local: leafLocal}
	witnesses := flattenedLeafRows(leafRel)
	if witnesses <= 0 {
		return nil
	}
	if leafBase.plan.RowsExamined < witnesses {
		witnesses = leafBase.plan.RowsExamined
	}
	driver := *leafBase.plan
	driver.CostRows, driver.OutputRows = witnesses, witnesses
	driver.Details = cloneAccessPathDetails(driver.Details)
	driver.Details["local_predicates"] = leafLocal

	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	parentChecks := outerTableLocalPredicateDetails(parent)
	parentLookup := buildReverseClusteredPKLookup(costCtx, parent, parentInfo, reverse, parentChecks, 0, false, design, options)
	if parentLookup == nil {
		return nil
	}
	joined := buildNestedLoopPlan(&driver, parentLookup, witnesses, witnesses, reverse)
	currentRows := witnesses

	joinedTables := map[int]bool{parent.ID: true}
	remaining := make([]*LogicalTable, 0, len(scope.OuterQuery.Tables)-1)
	for _, tbl := range scope.OuterQuery.Tables {
		if tbl != nil && tbl.ID != parent.ID {
			remaining = append(remaining, tbl)
		}
	}
	sort.Slice(remaining, func(i, j int) bool {
		if remaining[i].ID != remaining[j].ID {
			return remaining[i].ID < remaining[j].ID
		}
		return remaining[i].Alias < remaining[j].Alias
	})

	for len(remaining) > 0 {
		if ctx.Err() != nil {
			return nil
		}
		nextIdx := -1
		var nextLookup *PlanNode
		var nextPreds []LogicalJoinPredicate
		for i, cand := range remaining {
			preds := joinPredicatesIntoTable(scope.OuterQuery.Joins, joinedTables, cand.ID)
			if len(preds) == 0 {
				continue
			}
			candBase, err := b.estimateJoinBaseTable(ctx, cand, design, nil, options)
			if err != nil || candBase == nil || candBase.plan == nil {
				continue
			}
			lookup, _, _ := b.parameterizedLookupPlan(cand, preds, design, candBase.plan, options)
			if lookup == nil || len(lookup.UsedIndexes) == 0 {
				continue
			}
			if nextLookup == nil || lookup.TotalCost < nextLookup.TotalCost {
				nextIdx = i
				nextLookup = lookup
				nextPreds = preds
			}
		}
		if nextIdx < 0 || nextLookup == nil {
			return nil
		}
		nextTbl := remaining[nextIdx]
		fanout := maxInt64(planCostRows(nextLookup), 1)
		currentRows = clampRows(float64(currentRows) * float64(fanout))
		joined = buildNestedLoopPlan(joined, nextLookup, currentRows, currentRows, nextPreds)
		joinedTables[nextTbl.ID] = true
		remaining = slices.Delete(remaining, nextIdx, nextIdx+1)
	}

	return b.buildReverseWeedoutNode(costCtx.Cost, reverseWeedoutSpec{
		child:                joined,
		outer:                scope.OuterRoot,
		location:             subquery.Location,
		drivingTable:         leaf.Alias,
		rowIdentity:          scope.OuterRowID.KeyColumns,
		keyBytes:             scope.OuterRowID.TotalKeyBytes,
		inputRows:            currentRows,
		multiTableOuter:      true,
		distinctBoundDetailK: "lookup_output_upper_estimate",
	})
}

// buildReverseWeedoutNode is the single unified DuplicateWeedout pricing and
// wrapping helper shared by all ReverseWitnessWeedout topologies.
func (b *InternalWhatIfBackend) buildReverseWeedoutNode(model *costModel, spec reverseWeedoutSpec) *PlanNode {
	distinct := minInt64(spec.inputRows, planCostRows(spec.outer))
	temp := weedoutWork{
		probes:    uint64(spec.inputRows),
		maxKeys:   distinct,
		keyBytes:  spec.keyBytes,
		heapBytes: b.weedoutHeapBytes(),
	}
	if spec.observed != nil {
		hits, _ := spec.observed.LogicalHits()
		temp.minKeys, temp.maxKeys = hits, hits
		temp.probes = max(temp.probes, uint64(temp.minKeys))
	}
	charge := temp.charge(model)
	plan := wrapPlanNode(spec.child, PlanDuplicateWeedout, charge.upper, spec.outer.OutputRows, true)
	plan.CostRows = temp.maxKeys
	plan.Properties.Ordering = nil
	if spec.observed != nil {
		plan.OutputRows = temp.maxKeys
	}
	detailKey := spec.distinctBoundDetailK
	if detailKey == "" {
		detailKey = "lookup_output_upper_estimate"
	}
	detailBound := distinct
	if detailKey == "distinct_rows_upper_bound" {
		detailBound = temp.maxKeys
	}
	plan.Details = map[string]any{
		"strategy":      "DUPLICATE_WEEDOUT",
		"location":      spec.location,
		"row_identity":  slices.Clone(spec.rowIdentity),
		"driving_table": spec.drivingTable,
		"input_rows":    spec.inputRows,
		detailKey:       detailBound,
	}
	if spec.multiTableOuter {
		plan.Details["multi_table_outer_identity"] = true
	}
	temp.record(plan.Details, charge)
	return plan
}

// buildReverseClusteredPKLookup is the single unified upward clustered PK
// eq_ref lookup builder shared across ReverseWitnessWeedout and multi-level
// LooseScan.
func buildReverseClusteredPKLookup(costCtx *CostContext, table *LogicalTable, info *db.TableInfo,
	reverse []LogicalJoinPredicate, checks []string, extraResiduals int, exactKeyMatch bool,
	design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	model := costCtx.Cost
	for _, primary := range resolved.Indexes {
		if primary == nil || !primary.IsPrimary || !primary.IsUnique || len(primary.ColumnsL) == 0 {
			continue
		}
		if exactKeyMatch && len(primary.ColumnsL) != len(reverse) {
			continue
		}
		var params []string
		for _, key := range primary.ColumnsL {
			for _, p := range reverse {
				if p.Right.Column == key {
					params = append(params, p.Left.Table+"."+p.Left.Column)
					break
				}
			}
		}
		if len(params) == 0 || len(params) != len(primary.ColumnsL) {
			continue
		}
		lookup := parameterizedIndexLookup(costCtx, table, info, primary, refFanout{1, len(params), "unique_equality"}, len(params), params, nil, nil)
		readCost := model.IOBlockReadCost
		if options.WholeQueryCost {
			readCost = refReadCost(costCtx, info, primary, 1, false)
		}
		lookup.StartupCost = readCost
		residuals := len(checks) + extraResiduals + len(reverse) - len(params)
		lookup.RunCost = float64(1+residuals) * model.RowEvaluateCost
		lookup.TotalCost = lookup.StartupCost + lookup.RunCost
		if checks != nil {
			lookup.Details["local_predicates"] = checks
		}
		lookup.Details["local_predicates_covered"] = residuals == 0
		return lookup
	}
	return nil
}

// compositeSemiJoinInner reports whether a subquery's inner block contains
// multiple tables or nested eligible EXISTS subqueries (MySQL's classic
// executor cannot buffer the first table of a multi-table FirstMatch inner).
func (b *InternalWhatIfBackend) compositeSemiJoinInner(sub *LogicalSubquery) bool {
	if len(sub.Query.Tables) > 1 {
		return true
	}
	for _, child := range sub.Query.Subqueries {
		if child != nil && child.Type == SubqueryTypeExists && b.allowsExistsStrategy(sub.Query, child, 0) {
			return true
		}
	}
	return false
}

// mergedExistsRelationsForSubquery extracts the validated positive-EXISTS
// single-table-per-level chain starting at query through target.
func (b *InternalWhatIfBackend) mergedExistsRelationsForSubquery(query *LogicalQuery, target *LogicalSubquery) []semiJoinRelation {
	if query == nil || target == nil {
		return nil
	}
	var nest []semiJoinRelation
	var parent *LogicalTable
	var incoming int
	for block := query; ; {
		stmt, ok := simpleExistsSelect(block)
		if !ok {
			return nil
		}
		if block != query && (len(block.Subqueries) > 1 || stmt.Limit != nil) {
			return nil
		}
		table := block.Tables[0]
		info := b.tableInfoForLogical(table)
		if info == nil || info.Meta == nil {
			return nil
		}
		var edge *LogicalSubquery
		var predicate parser.ExprNode
		ignored := block.redundantExistsExprs
		if block == query {
			edge = target
			if len(block.Subqueries) > 1 {
				combined := make(map[parser.ExprNode]bool, len(block.redundantExistsExprs)+len(block.Subqueries)-1)
				for expr := range block.redundantExistsExprs {
					combined[expr] = true
				}
				for _, sib := range block.Subqueries {
					if sib == nil || sib == target || sib.Location != "WHERE" {
						continue
					}
					if !requiredWhereTerm(stmt.Where, sib.PredicateExpr) {
						return nil
					}
					combined[sib.PredicateExpr] = true
				}
				ignored = combined
			}
		} else if len(block.Subqueries) == 1 {
			edge = block.Subqueries[0]
		}
		edgeCount := 0
		if edge != nil {
			edgeCount = 1
			if !isPositiveExistsConjunct(stmt.Where, edge) || !b.allowsExistsStrategy(block, edge, 0) {
				return nil
			}
			if _, ok := simpleExistsSelect(edge.Query); !ok || !existenceCorrelationsBelongTo(edge.CorrelationExpr, edge.Query.Tables[0], table) {
				return nil
			}
			predicate = edge.PredicateExpr
		}
		local, ok := nestedDriverLocalChecksWithRedundant(table, info, stmt, predicate, parent, ignored)
		if !ok || countConjuncts(stmt.Where) != incoming+len(local)+edgeCount+len(ignored) {
			return nil
		}
		nest = append(nest, semiJoinRelation{block: block, table: table, info: info, local: local, next: edge})
		// sql_resolver.cc::flatten_subqueries reserves one slot for possible
		// materialization in addition to this chain's merged leaf tables.
		const maxJoinTables = 61 // MySQL's table_map has three pseudo-table bits.
		if len(nest)+1 > maxJoinTables {
			return nil
		}
		if edge == nil {
			return nest
		}
		parent, incoming, block = table, len(edge.Correlations), edge.Query
	}
}

func flattenedChainSupportsClusteredInnoDB(nest []semiJoinRelation) bool {
	for _, r := range nest {
		if !flattenedInnoDB(r.info) || !r.info.HasStats() || r.info.GetTableRows() <= 0 {
			return false
		}
	}
	return len(nest) > 0
}

func flattenedInnoDB(info *db.TableInfo) bool {
	return info != nil && info.Meta != nil && strings.EqualFold(info.Meta.Engine, "InnoDB")
}

// flattenedLeafRows bounds independent witness rows from single-column local
// equality marginals without assuming independence.
func flattenedLeafRows(relation semiJoinRelation) int64 {
	table, info := relation.table, relation.info
	rows := info.GetTableRows()
	if len(relation.local) == 0 {
		return rows
	}
	dnf := scopeAccessPredicates(table.Node, true).dnf
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return rows
	}
	matched := rows
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition != nil && condition.Value != nil {
			if freq, known := existenceLocalEqualityFrequency(info, condition); known {
				matched = minInt64(matched, workRoundedRows(float64(rows)*freq, rows))
			}
		}
	}
	return matched
}

// nestedDriverLocalChecksWithRedundant verifies that a query block inside a
// merged EXISTS chain contains only deterministic local equalities and direct
// correlation equalities to parent (plus nested/redundant conjuncts).
func nestedDriverLocalChecksWithRedundant(table *LogicalTable, info *db.TableInfo, stmt *parser.SelectStmt, nested parser.ExprNode, parent *LogicalTable, redundant map[parser.ExprNode]bool) ([]string, bool) {
	if info == nil || info.Meta == nil || len(info.Meta.Partitions) > 0 || stmt.Fields == nil || (stmt.SelectStmtOpts != nil && stmt.StraightJoin) {
		return nil, false
	}
	for _, field := range stmt.Fields.Fields {
		switch x := field.Expr.(type) {
		case *parser.ValueExpr:
		case *parser.ColumnNameExpr:
			if !existenceColumnBelongsTo(x.Name, table) {
				return nil, false
			}
		default:
			if field.WildCard == nil {
				return nil, false
			}
		}
	}
	if stmt.OrderBy != nil {
		for _, item := range stmt.OrderBy.Items {
			col, ok := item.Expr.(*parser.ColumnNameExpr)
			if !ok || !existenceColumnBelongsTo(col.Name, table) {
				return nil, false
			}
		}
	}
	var checks []string
	var visit func(parser.ExprNode) bool
	visit = func(expr parser.ExprNode) bool {
		if expr == nested || redundant[expr] {
			return true
		}
		switch e := expr.(type) {
		case *parser.ParenthesesExpr:
			return visit(e.Expr)
		case *parser.BinaryOperationExpr:
			if e.Op == parser.OpLogicAnd {
				return visit(e.L) && visit(e.R)
			}
			if e.Op != parser.OpEQ {
				return false
			}
			left, lcol := e.L.(*parser.ColumnNameExpr)
			right, rcol := e.R.(*parser.ColumnNameExpr)
			if lcol && rcol {
				return parent != nil && ((existenceColumnBelongsTo(left.Name, table) && existenceColumnBelongsTo(right.Name, parent)) || (existenceColumnBelongsTo(right.Name, table) && existenceColumnBelongsTo(left.Name, parent)))
			}
			column, value := left, e.R
			if rcol {
				column, value = right, e.L
			}
			literal, ok := value.(*parser.ValueExpr)
			if column == nil || !ok || !existenceColumnBelongsTo(column.Name, table) {
				return false
			}
			if !fixedOrderKeyValue(info, column.Name.Name.L, literal.GetValue()) {
				if _, ok := extractTypedConstant(info.GetColumn(column.Name.Name.L), literal.GetValue()); !ok {
					return false
				}
			}
			checks = append(checks, exprDetail(e))
			return true
		}
		return false
	}
	if !visit(stmt.Where) {
		return nil, false
	}
	sort.Strings(checks)
	return checks, true
}

// nestedDriverReversePredicates validates upward full-PK correlation predicates
// from middle to outer using CheckCorrelationCompatibility.
func nestedDriverReversePredicates(subquery *LogicalSubquery, outer, middle *LogicalTable, outerInfo, middleInfo *db.TableInfo) ([]LogicalJoinPredicate, []string, bool) {
	reverse := make([]LogicalJoinPredicate, 0, len(subquery.Correlations))
	bound := make(map[string]bool)
	source := make(map[string]bool)
	for _, p := range subquery.Correlations {
		m, o, ok := splitInnerOuterCorrelation(p)
		if !ok || p.Op != parser.OpEQ || m.TableID != middle.ID || middle.Node.Canonicalizer().Identifier(o.Table) != outer.Node.Canonicalizer().Identifier(outer.Alias) {
			return nil, nil, false
		}
		a, b := middleInfo.GetColumn(m.Column), outerInfo.GetColumn(o.Column)
		compat := CheckCorrelationCompatibility(a, b, p.Op)
		if !compat.IndexRefUsable || !compat.IndexEqRefUnique || compat.HasNullableSide || source[m.Column] || bound[o.Column] {
			return nil, nil, false
		}
		m.TableID, m.Table = -1, middle.Alias // Rebind the driver as the outer argument of the lookup.
		o.TableID, o.Table = outer.ID, outer.Alias
		reverse = append(reverse, LogicalJoinPredicate{Left: m, Right: o, Op: parser.OpEQ})
		bound[o.Column], source[m.Column] = true, true
	}
	pk := outerInfo.GetPrimaryKeyColumns("", "")
	if len(pk) == 0 {
		return nil, nil, false
	}
	identity := make([]string, 0, len(pk))
	for _, column := range pk {
		if !bound[column] {
			return nil, nil, false
		}
		identity = append(identity, outer.Alias+"."+column)
	}
	sort.Slice(reverse, func(i, j int) bool { return reverse[i].Left.Column < reverse[j].Left.Column })
	return reverse, identity, true
}

func joinPredicatesIntoTable(all []LogicalJoinPredicate, joined map[int]bool, targetID int) []LogicalJoinPredicate {
	var preds []LogicalJoinPredicate
	for _, jp := range all {
		if jp.Op != parser.OpEQ {
			continue
		}
		if joined[jp.Left.TableID] && jp.Right.TableID == targetID {
			preds = append(preds, jp)
		} else if joined[jp.Right.TableID] && jp.Left.TableID == targetID {
			preds = append(preds, LogicalJoinPredicate{Left: jp.Right, Right: jp.Left, Op: jp.Op})
		}
	}
	return preds
}

func outerTableLocalPredicateDetails(table *LogicalTable) []string {
	if table == nil || table.Node == nil {
		return nil
	}
	dnf := scopeAccessPredicates(table.Node, true).dnf
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	var checks []string
	for _, cond := range dnf.Conjuncts[0].OpConditions.Data() {
		if cond != nil && cond.Value != nil && cond.Expr != nil {
			checks = append(checks, exprDetail(cond.Expr))
		}
	}
	sort.Strings(checks)
	return checks
}

// existenceTypedConstantFrequency resolves the marginal frequency of a
// TypedConstant propagated across a correlation link during reverse-driver
// estimation, preserving strict statistical provenance (no fabricated 1/NDV
// when PageSamples is populated and reports 0 hits).
func existenceTypedConstantFrequency(info *db.TableInfo, col string, tc TypedConstant) (float64, bool) {
	return existenceTypedConstantFrequencyWithCache(info, col, tc, nil)
}

func existenceTypedConstantFrequencyWithCache(info *db.TableInfo, col string, tc TypedConstant, cache *db.SampleMatchCache) (float64, bool) {
	if info == nil || col == "" || tc.Kind == TypedConstUnknown {
		return 0, false
	}
	switch tc.Kind {
	case TypedConstInt:
		return existenceEqualityFrequencyWithCache(info, col, tc.IntVal, cache)
	case TypedConstString:
		return existenceEqualityFrequencyWithCache(info, col, tc.StrVal, cache)
	case TypedConstTemporal, TypedConstDecimal:
		if info.GetStats() != nil && len(info.GetStats().GetPageSamples()) > 0 {
			return 0, false
		}
		if cs := info.GetColumnStats(col); cs != nil && cs.DistinctCount > 0 {
			return 1.0 / float64(cs.DistinctCount), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// --- Thin internal compatibility facades for existing unit tests and classic EXPLAIN callers ---

func (b *InternalWhatIfBackend) buildCorrelatedExistsRangePlan(query *LogicalQuery, outer, detail *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	return b.buildSingleLevelDetailWeedout(query, outer, detail, subquery, design, options)
}

func (b *InternalWhatIfBackend) mergedExistsRelations(query *LogicalQuery) []semiJoinRelation {
	if query == nil || len(query.Subqueries) != 1 {
		return nil
	}
	return b.mergedExistsRelationsForSubquery(query, query.Subqueries[0])
}

func (b *InternalWhatIfBackend) mergedExistsCandidates(ctx context.Context, query *LogicalQuery, outer *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) (weedout, loose *PlanNode) {
	if query == nil || len(query.Subqueries) != 1 {
		return nil, nil
	}
	return b.mergedExistsCandidatesForSubquery(ctx, query, query.Subqueries[0], outer, design, options)
}

func (b *InternalWhatIfBackend) mergedExistsCandidatesForSubquery(ctx context.Context, query *LogicalQuery,
	target *LogicalSubquery, outer *PlanNode, design *PhysicalDesign, options OptimizeOptions) (weedout, loose *PlanNode) {
	if !options.WholeQueryCost || outer == nil || (outer.Operator != PlanIndexScan && outer.Operator != PlanTableScan) {
		return nil, nil
	}
	nest := b.mergedExistsRelationsForSubquery(query, target)
	if len(nest) < 2 {
		return nil, nil
	}
	observed := b.scopedObservedEvidence(query, options)
	if b.allowsExistsStrategy(query, nest[0].next, db.SemijoinWeedout) {
		weedout = b.buildChainLeafWeedout(ctx, nest, outer, design, options, observed)
	}
	if b.allowsExistsStrategy(query, nest[0].next, db.SemijoinLooseScan) {
		loose = b.buildChainLooseScan(nest, outer, design, options)
	}
	return weedout, loose
}

func (b *InternalWhatIfBackend) buildNestedExistsDriver(ctx context.Context, query *LogicalQuery, outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions, observed *OrderedProbeProfile) (*PlanNode, float64, []string) {
	if outer == nil || (outer.Operator != PlanTableScan && outer.Operator != PlanIndexScan) {
		return nil, 0, nil
	}
	nest := b.mergedExistsRelationsForSubquery(query, subquery)
	return b.buildChainIntermediateWeedout(ctx, query, nest, outer, design, options, b.scopedObservedEvidenceFromProfile(query, options, observed))
}

func nestedDriverLocalChecks(table *LogicalTable, info *db.TableInfo, stmt *parser.SelectStmt, nested parser.ExprNode, parent *LogicalTable) ([]string, bool) {
	return nestedDriverLocalChecksWithRedundant(table, info, stmt, nested, parent, nil)
}

func flattenedClusteredLookup(model *costModel, table *LogicalTable, info *db.TableInfo, reverse []LogicalJoinPredicate,
	checks []string, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	costCtx := &CostContext{Cost: model, wholeQueryCost: options.WholeQueryCost}
	return buildReverseClusteredPKLookup(costCtx, table, info, reverse, checks, 0, false, design, options)
}
