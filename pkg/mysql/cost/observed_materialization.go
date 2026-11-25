package cost

import (
	"context"
	"math"
)

func (b *InternalWhatIfBackend) compareObservedMaterialization(ctx context.Context, query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions, paths []*AccessPathEstimate, estimate *QueryPlanEstimate) error {
	root := estimate.Root
	if root == nil || root.Operator != PlanLimit || queryCalculatesFoundRows(query) {
		return nil
	}
	count, ok := planDetailInt64(root.Details, "count")
	offset, hasOffset := planDetailInt64(root.Details, "offset")
	if !ok || !hasOffset || count <= 0 || offset < 0 {
		return nil
	}
	obs := b.scopedObservedEvidence(query, options)
	if !obs.HasBuild() {
		return nil
	}
	driver, ok := b.orderedExistenceDriver(query, design, options)
	if !ok {
		return nil
	}
	candidate, unknownCost, err := b.observedMaterializeLookupScopedWithUnknown(ctx, obs, driver, paths, count, offset)
	bestKnown := root.TotalCost
	if candidate != nil && candidate.OutputRows == root.OutputRows && candidate.TotalCost < bestKnown {
		bestKnown = candidate.TotalCost
	}
	if !math.IsInf(unknownCost, 1) && unknownCost <= bestKnown && unknownCost < root.TotalCost {
		*estimate = QueryPlanEstimate{
			UnsupportedScope: true,
			Unsupported:      []string{missingIndexOrderEvidence},
		}
		return err
	}
	if candidate != nil && candidate.OutputRows == root.OutputRows {
		if candidate.TotalCost < root.TotalCost {
			recordCompetingCostLowerBound(candidate, root)
			estimate.Root = candidate
			estimate.Confidence = math.Min(estimate.Confidence, 0.65)
			estimate.Warnings = append(withoutCensusPlanWarnings(estimate.Warnings), materializedCensusWarning)
			if _, exact := candidate.Details["observed_prefix_hits"]; !exact {
				estimate.Warnings = append(estimate.Warnings, estimatedCensusPrefixWarning)
			}
			estimate.Warnings = uniqueCostStrings(estimate.Warnings)
			finalizePlanEstimate(estimate)
		} else {
			recordCompetingCostLowerBound(root, candidate)
		}
	}
	return err
}

// Build all matching inner rows (2-level EXISTS) or middle/leaf pairs (3-level
// EXISTS) once. Deduplicate their complete correlation tuple before probing
// from the ordered outer input. LIMIT can reduce the outer lookups, but cannot
// fractionally consume this build.
func (b *InternalWhatIfBackend) observedMaterializeLookup(ctx context.Context, query *LogicalQuery, driver existenceDriver,
	paths []*AccessPathEstimate, p *OrderedProbeProfile, count, offset int64) (*PlanNode, error) {
	obs := b.scopedObservedEvidenceFromProfile(query, driver.options, p)
	plan, _, err := b.observedMaterializeLookupScopedWithUnknown(ctx, obs, driver, paths, count, offset)
	return plan, err
}

func (b *InternalWhatIfBackend) observedMaterializeLookupScopedWithUnknown(ctx context.Context, obs *ScopedObservedEvidence,
	driver existenceDriver, paths []*AccessPathEstimate, count, offset int64) (*PlanNode, float64, error) {
	buildSpec, ok := obs.MaterializeBuildCounts(driver)
	if !ok {
		return nil, math.Inf(1), nil
	}
	chain := buildSpec.Chain
	middleSub := buildSpec.MiddleSub
	middle := buildSpec.Middle
	middleInfo := buildSpec.MiddleInfo
	leafSub := buildSpec.LeafSub
	leaf := buildSpec.Leaf
	probe := buildSpec.LeafProbe
	prefixScope := obs.OrderedOuterPrefix(limitRequiredRows(count, offset), true)
	prefix, exact := prefixScope.Counts, prefixScope.ExactRank
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		if _, order := driver.ordering(path); order != orderSupported {
			return math.Inf(1)
		}
		cost, _, _ := obs.PriceOuterPath(driver, path, prefix.Bindings)
		return cost
	})
	unknownPath := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		if _, order := driver.ordering(path); order != orderUnknown {
			return math.Inf(1)
		}
		cost, _, _ := obs.PriceOuterPath(driver, path, prefix.Bindings)
		return cost
	})
	if path == nil && unknownPath == nil {
		return nil, math.Inf(1), nil
	}
	buildPath, err := b.selectIndependentMaterializeBuildPath(middle, driver.design, driver.options)
	if err != nil || buildPath == nil {
		return nil, math.Inf(1), err
	}
	scanNode := buildPath.PlanNode(logicalRelationKey(middle), middle.RealName, middle.Alias)
	boundAccessDetails(scanNode.Details, middle.Node)
	scan := *scanNode
	work := buildSpec.Counts
	scan.OutputRows, scan.CostRows = work.EligibleRows, work.EligibleRows
	costCtx := b.observedCostContext(driver.options)
	model := costCtx.Cost
	var buildInput *PlanNode
	if len(chain) == 2 {
		buildInput = &scan
	} else {
		misses := work.EligibleRows - work.MatchingRows
		leafPricing := b.resolveObservedLookupPricing(leaf, probe.lookup, driver.design, driver.options)
		lookup := observedLookup(probe.lookup, work.EligibleRows, work.JoinedRows, misses, costCtx, leafPricing)
		pairs := buildNestedLoopPlan(&scan, lookup, work.JoinedRows, work.JoinedRows, leafSub.Correlations)
		pairs.RowsExamined = scan.RowsExamined + work.JoinedRows + misses
		pairs.CostRows = work.JoinedRows
		pairs.Details["executions"] = work.EligibleRows
		buildInput = pairs
	}
	keyParts := float64(len(obs.Profile().Levels[1].Links))
	keyCost := keyParts * model.KeyCompareCost
	keyBytes := materializeCorrelationWidth(middleInfo, middleSub.Correlations)
	heapBytes := b.weedoutHeapBytes()
	buildWork := weedoutWork{
		probes:    0,
		minKeys:   work.DistinctKeys,
		maxKeys:   work.DistinctKeys,
		keyBytes:  keyBytes,
		heapBytes: heapBytes,
	}
	buildCharge := buildWork.charge(model)
	buildKeyWork := float64(work.JoinedRows) * keyCost
	buildLower := buildCharge.lower + buildKeyWork
	buildUpper := buildCharge.upper + buildKeyWork
	temp := wrapPlanNode(buildInput, PlanSubqueryMaterialize, buildUpper, work.DistinctKeys, true)
	temp.CostRows = work.DistinctKeys
	temp.Properties.Materialized = true
	temp.Details = map[string]any{
		"strategy":          "MATERIALIZE_DISTINCT",
		"binding_tuple":     joinPredicateDetails(middleSub.Correlations),
		"input_rows":        work.JoinedRows,
		"temp_cost_lower":   buildLower,
		"temp_cost_upper":   buildUpper,
		"temp_storage":      buildCharge.storage,
		"temp_writes_lower": work.DistinctKeys,
		"temp_writes_upper": work.DistinctKeys,
	}
	if keyBytes > 0 {
		temp.Details["temp_key_bytes"] = keyBytes
	}
	if heapBytes > 0 {
		temp.Details["max_heap_table_size"] = heapBytes
	}

	// Each outer binding checks its complete temporary key; only hits read
	// a matching temp row. The immutable build is shared by full and prefix,
	// and probes use the same MEMORY/DISK tier as the materialized temp table.
	probeRowLower, probeRowUpper := model.MemoryTempTableRowCost, model.MemoryTempTableRowCost
	switch buildCharge.storage {
	case "DISK":
		probeRowLower, probeRowUpper = model.DiskTempTableRowCost, model.DiskTempTableRowCost
	case "MEMORY_OR_DISK":
		probeRowUpper = model.DiskTempTableRowCost
	}
	probeCost := func(w ProbeWorkCounts, rowCost float64) float64 {
		return float64(w.Bindings)*keyCost + float64(w.Hits)*rowCost
	}
	prefixProbeUpper := probeCost(prefix, probeRowUpper)
	prefixProbeLower := probeCost(prefix, probeRowLower)
	unknownCost := math.Inf(1)
	if unknownPath != nil {
		unknownOuterCost, _, _ := obs.PriceOuterPath(driver, unknownPath, prefix.Bindings)
		unknownCost = temp.TotalCost + unknownOuterCost + prefixProbeUpper
	}
	if path == nil {
		return nil, unknownCost, nil
	}
	fullCounts := obs.FullCounts()
	outerCostFull, outerRowsFull, contiguous := obs.PriceOuterPath(driver, path, fullCounts.Bindings)
	outer := path.PlanNode(logicalRelationKey(driver.table), driver.table.RealName, driver.table.Alias)
	boundAccessDetails(outer.Details, driver.table.Node)
	outer.TotalCost, outer.RowsExamined = outerCostFull, outerRowsFull
	outer.StartupCost = math.Min(outer.StartupCost, outer.TotalCost)
	outer.RunCost = outer.TotalCost - outer.StartupCost
	outer.OutputRows, outer.CostRows = fullCounts.Bindings, fullCounts.Bindings
	outer.Properties.Ordering, _ = driver.ordering(path)
	total := temp.TotalCost + outer.TotalCost + probeCost(fullCounts, probeRowUpper)
	startup := temp.TotalCost + outer.StartupCost
	join := &PlanNode{Operator: PlanSemiJoin, Children: []*PlanNode{outer, temp}, Properties: outer.Properties,
		TotalCost: total, StartupCost: startup, RunCost: total - startup, OutputRows: fullCounts.Hits, CostRows: fullCounts.Hits,
		UsedIndexes: mergeIndexRefs(outer.UsedIndexes, temp.UsedIndexes), RowsExamined: temp.RowsExamined + outer.RowsExamined + fullCounts.Bindings,
		Details: map[string]any{"strategy": "MATERIALIZE_LOOKUP", "executions": fullCounts.Bindings}}
	limited := buildLimitPlanWithCostPolicy(join, count, offset, false, false)
	outerCost, outerRead := observedOuterWork(path, contiguous, prefix.Bindings)
	limited.TotalCost = temp.TotalCost + outerCost + prefixProbeUpper
	limited.StartupCost = math.Min(limited.TotalCost, startup)
	limited.RunCost = limited.TotalCost - limited.StartupCost
	limited.RowsExamined = temp.RowsExamined + outerRead + prefix.Bindings
	limited.Details["processed_outer_bindings"] = prefix.Bindings
	if prefixProbeUpper > prefixProbeLower {
		limited.Details[probeTempCostLowerKey] = prefixProbeLower
		limited.Details[probeTempCostUpperKey] = prefixProbeUpper
	}
	if exact {
		limited.Details["observed_prefix_hits"] = prefix.Hits
	}
	return limited, unknownCost, nil
}

// selectIndependentMaterializeBuildPath enumerates all local, non-parameterized
// access paths for the materialized build table (including full scans and local
// ref/range paths) and selects the cheapest legal build access. Paths that rely
// solely on unbound outer correlations cannot drive an independent build.
func (b *InternalWhatIfBackend) selectIndependentMaterializeBuildPath(middle *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions) (*AccessPathEstimate, error) {
	resolved, err := resolveLogicalTableIndexes(design, middle, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil, err
	}
	localFilterCols := localMaterializeFilterColumns(middle)
	paths := enumerateAccessPathsWithCache(b.DBCtx, resolved.Indexes, middle.Node, TableInfoMap{TableInfos: b.TableInfos},
		&AccessPathOptions{WholeQueryCost: true, RequireIndex: resolved.Force}, b.SampleMatchCache())
	return selectParentAccessPath(paths, func(p *AccessPathEstimate) float64 {
		if p == nil || len(p.Properties.ParameterizedBy) > 0 {
			return math.Inf(1)
		}
		switch p.AccessMethod {
		case AccessMethodTableScan, AccessMethodIndexScan:
			return p.TotalCost
		case AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexRangeScan, AccessMethodConstRow:
			if len(p.indexes) != 1 || p.indexes[0] == nil || len(p.indexes[0].ColumnsL) == 0 {
				return math.Inf(1)
			}
			if !localFilterCols[p.indexes[0].ColumnsL[0]] {
				return math.Inf(1)
			}
			return p.TotalCost
		default:
			return math.Inf(1)
		}
	}), nil
}

func localMaterializeFilterColumns(table *LogicalTable) map[string]bool {
	cols := make(map[string]bool)
	if table == nil || table.Node == nil {
		return cols
	}
	dnf := table.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow {
		return cols
	}
	for _, conjunct := range dnf.Conjuncts {
		if conjunct == nil || conjunct.OpConditions == nil {
			continue
		}
		for _, cond := range conjunct.OpConditions.Data() {
			if cond != nil && cond.Value != nil && cond.ColumnL != "" {
				cols[cond.ColumnL] = true
			}
		}
	}
	return cols
}
