package cost

import (
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

// observedLookupPricing carries the resolved physical metadata for one observed
// lookup level so page reads follow the table's buffer-pool and covering-index
// I/O cost model instead of assuming all reads hit memory.
type observedLookupPricing struct {
	info    *db.TableInfo
	index   *db.VirtualIndex
	covered bool
}

func (b *InternalWhatIfBackend) resolveObservedLookupPricing(table *LogicalTable, lookup *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) observedLookupPricing {
	if table == nil || lookup == nil || len(lookup.UsedIndexes) != 1 {
		return observedLookupPricing{}
	}
	info := b.tableInfoForLogical(table)
	if info == nil {
		return observedLookupPricing{}
	}
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return observedLookupPricing{info: info}
	}
	for _, index := range resolved.Indexes {
		if index != nil && index.Name == lookup.UsedIndexes[0].Name {
			covered := coveringIndexColumns(table.Node, index, info, true)
			return observedLookupPricing{info: info, index: index, covered: covered}
		}
	}
	return observedLookupPricing{info: info}
}

func (b *InternalWhatIfBackend) observedProbePricing(query *LogicalQuery, probe *existenceProbe,
	design *PhysicalDesign, options OptimizeOptions, levels int) (middle, leaf observedLookupPricing) {
	if query == nil || probe == nil || len(query.Subqueries) != 1 || query.Subqueries[0] == nil || query.Subqueries[0].Query == nil {
		return middle, leaf
	}
	first := query.Subqueries[0].Query
	if len(first.Tables) == 0 {
		return middle, leaf
	}
	if levels == 2 {
		leaf = b.resolveObservedLookupPricing(first.Tables[0], probe.lookup, design, options)
		return middle, leaf
	}
	if levels == 3 && probe.child != nil && len(first.Subqueries) == 1 && first.Subqueries[0] != nil &&
		first.Subqueries[0].Query != nil && len(first.Subqueries[0].Query.Tables) > 0 {
		middle = b.resolveObservedLookupPricing(first.Tables[0], probe.lookup, design, options)
		leaf = b.resolveObservedLookupPricing(first.Subqueries[0].Query.Tables[0], probe.child.lookup, design, options)
	}
	return middle, leaf
}

func (b *InternalWhatIfBackend) observedCostContext(options OptimizeOptions) *CostContext {
	ctx := NewCostContext(b.DBCtx)
	ctx.wholeQueryCost = options.WholeQueryCost
	return ctx
}

// observedLookupReadCost prices observed index lookups using the buffer-pool
// and covering-index I/O model (refReadCost / pageReadCost). Empty lookups pay
// one index leaf seek; non-empty lookups pay covering leaf scans or clustered
// row fetches according to pricing.covered and TableStats.BufferPoolSize.
func observedLookupReadCost(costCtx *CostContext, pricing observedLookupPricing, executions, records, misses int64) float64 {
	if costCtx == nil || costCtx.Cost == nil {
		return 0
	}
	if !costCtx.wholeQueryCost || pricing.info == nil || pricing.index == nil {
		return float64(records+misses) * costCtx.Cost.MemoryBlockReadCost
	}
	var readCost float64
	if misses > 0 {
		// An empty lookup probes one index leaf page without fetching a clustered row.
		readCost += float64(misses) * refReadCost(costCtx, pricing.info, pricing.index, 1, !pricing.index.IsPrimary)
	}
	nonEmpty := executions - misses
	if records > 0 && nonEmpty > 0 {
		avgRows := float64(records) / float64(nonEmpty)
		readCost += float64(nonEmpty) * refReadCost(costCtx, pricing.info, pricing.index, avgRows, pricing.covered)
	}
	return readCost
}

func observedProbeInnerWork(w ProbeWorkCounts, levels int, costCtx *CostContext,
	middlePricing, leafPricing observedLookupPricing) (cost float64, read int64) {
	if levels == 2 {
		misses := maxInt64(w.LeafProbes-w.Hits, 0)
		leafRead := observedLookupReadCost(costCtx, leafPricing, w.LeafProbes, w.Hits, misses)
		return leafRead + float64(w.Hits)*costCtx.Cost.RowEvaluateCost, w.LeafProbes
	}
	middleRead := observedLookupReadCost(costCtx, middlePricing, w.Bindings, w.LeafProbes, w.MiddleMisses)
	leafMisses := maxInt64(w.LeafProbes-w.Hits, 0)
	leafRead := observedLookupReadCost(costCtx, leafPricing, w.LeafProbes, w.Hits, leafMisses)
	evalCost := float64(w.LeafProbes+w.Hits) * costCtx.Cost.RowEvaluateCost
	return middleRead + leafRead + evalCost, 2*w.LeafProbes + w.MiddleMisses
}

// observedOuterRange proves that advancing one entry advances one binding from
// the observed population. A scan across other tenants may deliver the same
// outer rows in the same order, while reading an unknown number of extra rows.
func (d existenceDriver) observedOuterRange(path *AccessPathEstimate, filters []ProbeFilter) bool {
	// The census is over every local filter. A subset recovered by access
	// planning cannot establish a physical range for that population.
	if len(filters) != len(d.fixed) {
		return false
	}
	for _, f := range filters {
		if !d.fixed[f.Column] {
			return false
		}
	}
	if len(d.fixed) == 0 {
		return true
	}
	if (path.AccessMethod != AccessMethodIndexRef && path.AccessMethod != AccessMethodIndexEqRef) || len(path.indexes) != 1 {
		return false
	}
	prefix := 0
	for i, col := range path.indexes[0].ColumnsL {
		if !d.fixed[col] || !d.info.IndexPartCoversValue(path.indexes[0], i) {
			break
		}
		prefix++
	}
	return prefix == len(d.fixed)
}

func observedOuterWork(path *AccessPathEstimate, contiguous bool, bindings int64) (float64, int64) {
	if !contiguous || path.RowsExamined <= 0 {
		// The profile counts qualifying bindings. It has no ordinal for a
		// matching row among the unfiltered physical index entries.
		return path.TotalCost, maxInt64(path.RowsExamined, bindings)
	}
	return path.StartupCost + path.RunCost*float64(bindings)/float64(path.RowsExamined), bindings
}

// One middle row read supplies one leaf lookup (for 3-level profiles), or each
// outer binding supplies one leaf lookup (for 2-level profiles). A successful
// leaf lookup returns its first row. Empty lookups still pay a key seek, but
// have no record to evaluate.
func observedProbeWork(path *AccessPathEstimate, contiguous bool, w ProbeWorkCounts, levels int,
	costCtx *CostContext, middlePricing, leafPricing observedLookupPricing) existencePrefixWork {
	outerCost, outerRows := observedOuterWork(path, contiguous, w.Bindings)
	innerCost, read := observedProbeInnerWork(w, levels, costCtx, middlePricing, leafPricing)
	examined := minInt64(outerRows, math.MaxInt64-read) + read
	return existencePrefixWork{bindings: w.Bindings, examined: examined, total: outerCost + innerCost}
}

// A lookup node carries per-execution work. Keep the integral counts alongside
// its rounded display values so fractional fanout and empty seeks stay visible.
func observedLookup(base *PlanNode, executions, records, misses int64, costCtx *CostContext, pricing observedLookupPricing) *PlanNode {
	node := *base
	divisor := float64(maxInt64(executions, 1))
	readCost := observedLookupReadCost(costCtx, pricing, executions, records, misses)
	node.TotalCost = (readCost + float64(records)*costCtx.Cost.RowEvaluateCost) / divisor
	singleSeek := costCtx.Cost.MemoryBlockReadCost
	if costCtx.wholeQueryCost && pricing.info != nil && pricing.index != nil {
		singleSeek = refReadCost(costCtx, pricing.info, pricing.index, 1, pricing.covered)
	}
	node.StartupCost = math.Min(node.TotalCost, singleSeek)
	node.RunCost = node.TotalCost - node.StartupCost
	node.OutputRows = int64(math.Round(float64(records) / divisor))
	node.CostRows = node.OutputRows
	node.RowsExamined = int64(math.Ceil(float64(records+misses) / divisor))
	node.Details = cloneAccessPathDetails(base.Details)
	node.Details["observed_executions"] = executions
	node.Details["observed_records"] = records
	node.Details["observed_empty_lookups"] = misses
	return &node
}

func (p *existenceProbe) observedPlan(w ProbeWorkCounts, levels int, costCtx *CostContext,
	middlePricing, leafPricing observedLookupPricing) *PlanNode {
	if levels == 2 {
		leaf := *p
		leaf.lookup = observedLookup(leaf.lookup, w.LeafProbes, w.Hits, maxInt64(w.LeafProbes-w.Hits, 0), costCtx, leafPricing)
		leaf.hit = float64(w.Hits) / float64(maxInt64(w.Bindings, 1))
		leaf.cost = leaf.lookup.TotalCost
		leaf.rowsRead = float64(w.LeafProbes) / float64(maxInt64(w.Bindings, 1))
		return leaf.plan()
	}
	middle := *p
	leaf := *p.child
	leaf.lookup = observedLookup(leaf.lookup, w.LeafProbes, w.Hits, maxInt64(w.LeafProbes-w.Hits, 0), costCtx, leafPricing)
	leaf.cost = leaf.lookup.TotalCost
	middle.child = &leaf
	middle.children = []*existenceProbe{&leaf}
	middle.lookup = observedLookup(middle.lookup, w.Bindings, w.LeafProbes, w.MiddleMisses, costCtx, middlePricing)
	middle.hit = float64(w.Hits) / float64(maxInt64(w.Bindings, 1))
	middle.dependentProbes = float64(w.LeafProbes) / float64(maxInt64(w.Bindings, 1))
	middle.cost = middle.lookup.TotalCost + middle.dependentProbes*leaf.cost
	middle.rowsRead = float64(2*w.LeafProbes+w.MiddleMisses) / float64(maxInt64(w.Bindings, 1))
	return middle.plan()
}

// A dependent WHERE plan invokes its own inner subtree for each qualifying
// outer binding. The census can price those invocations even when this plan
// lacks the complete indexes required to reuse measured lookup work.
func (b *InternalWhatIfBackend) finishObservedDependent(q *LogicalQuery, plan *PlanNode, design *PhysicalDesign, options OptimizeOptions, p *OrderedProbeProfile) (*PlanNode, []string) {
	full := *plan
	full.OutputRows, full.CostRows = p.Full.Hits, p.Full.Hits
	oldCalls, ok := planDetailInt64(plan.Details, "executions")
	if !ok || oldCalls <= 0 || len(plan.Children) != 2 {
		return b.finishPostWherePlan(q, &full, design, options, false), nil
	}
	outer, inner := *plan.Children[0], plan.Children[1]
	method, _ := outer.Details["access_method"].(string)
	path := &AccessPathEstimate{AccessMethod: AccessMethod(method), StartupCost: outer.StartupCost, RunCost: outer.RunCost,
		TotalCost: outer.TotalCost, RowsExamined: outer.RowsExamined}
	contiguous := false
	var outerDriver existenceDriver
	var hasDriver bool
	if driver, ok := b.orderedExistenceDriver(q, design, options); ok {
		outerDriver, hasDriver = driver, true
		if len(outer.UsedIndexes) == 1 {
			for _, index := range driver.indexes {
				if index != nil && index.Name == outer.UsedIndexes[0].Name {
					path.indexes = []*db.VirtualIndex{index}
					break
				}
			}
		}
		contiguous = driver.observedOuterRange(path, p.Levels[0].Filters)
	}
	if p.Full.Bindings == 0 {
		// There is no subquery invocation. An unfiltered scan must still
		// test all physical rows; an equality range pays one empty seek.
		if contiguous && (path.AccessMethod == AccessMethodIndexRef || path.AccessMethod == AccessMethodIndexEqRef) {
			costCtx := b.observedCostContext(options)
			seekCost := costCtx.Cost.MemoryBlockReadCost
			if hasDriver && len(path.indexes) == 1 && path.indexes[0] != nil {
				seekCost = refReadCost(costCtx, outerDriver.info, path.indexes[0], 1, !path.indexes[0].IsPrimary)
			}
			outer.TotalCost, outer.RowsExamined = seekCost, 1
		}
		outer.OutputRows, outer.CostRows = 0, 0
		outer.StartupCost = math.Min(outer.StartupCost, outer.TotalCost)
		outer.RunCost = outer.TotalCost - outer.StartupCost
		full = *wrapPlanNode(&outer, PlanCorrelatedSubquery, 0, 0, false)
		full.Properties = outer.Properties
		full.Details = cloneAccessPathDetails(plan.Details)
		full.Details["executions"] = int64(0)
		result := b.finishPostWherePlan(q, &full, design, options, false)
		if result.Operator == PlanLimit {
			result.Details["processed_outer_bindings"] = int64(0)
			result.Details["observed_prefix_hits"] = int64(0)
			result.Details["observed_leaf_probes"] = int64(0)
		}
		return result, nil
	}
	readsPerCall := float64(plan.RowsExamined-outer.RowsExamined) / float64(oldCalls)
	outer.TotalCost, outer.RowsExamined = observedOuterWork(path, contiguous, p.Full.Bindings)
	outer.StartupCost = math.Min(outer.StartupCost, outer.TotalCost)
	outer.RunCost = outer.TotalCost - outer.StartupCost
	outer.OutputRows, outer.CostRows = p.Full.Bindings, p.Full.Bindings
	full.Children = []*PlanNode{&outer, inner}
	full.Details = cloneAccessPathDetails(plan.Details)
	full.Details["executions"] = p.Full.Bindings
	full.TotalCost = outer.TotalCost + float64(p.Full.Bindings)*inner.TotalCost
	full.StartupCost = math.Min(full.StartupCost, full.TotalCost)
	full.RunCost = full.TotalCost - full.StartupCost
	full.RowsExamined = clampRows(float64(outer.RowsExamined) + float64(p.Full.Bindings)*readsPerCall)
	limited := b.finishPostWherePlan(q, &full, design, options, false)
	warnings := []string{estimatedCensusLookupWarning}
	if limited.Operator != PlanLimit || limited.Children[0] != &full || queryCalculatesFoundRows(q) {
		return limited, warnings // A blocking sort must evaluate every binding.
	}
	count, _ := planDetailInt64(limited.Details, "count")
	offset, _ := planDetailInt64(limited.Details, "offset")
	if count <= 0 {
		return limited, warnings
	}
	prefix, exact, _ := observedOuterPrefix(q, p, limitRequiredRows(count, offset))
	outerCost, outerRead := observedOuterWork(path, contiguous, prefix.Bindings)
	limited.TotalCost = outerCost + float64(prefix.Bindings)*inner.TotalCost
	limited.RowsExamined = clampRows(float64(outerRead) + float64(prefix.Bindings)*readsPerCall)
	limited.StartupCost = math.Min(full.StartupCost, limited.TotalCost)
	limited.RunCost = limited.TotalCost - limited.StartupCost
	limited.Details["processed_outer_bindings"] = prefix.Bindings
	if exact {
		limited.Details["observed_prefix_hits"] = prefix.Hits
	} else {
		warnings = append(warnings, estimatedCensusPrefixWarning)
	}
	return limited, warnings
}

// An empty census describes the qualifying outer rows. A complete equality
// access reaches an empty range with one seek. A scan with a residual must
// still read all entries to establish that none qualifies.
func (b *InternalWhatIfBackend) compareEmptyOuterExistence(query *LogicalQuery, paths []*AccessPathEstimate, driver existenceDriver, filters []ProbeFilter, estimate *QueryPlanEstimate) {
	costCtx := b.observedCostContext(driver.options)
	outerWork := func(path *AccessPathEstimate) (float64, int64) {
		if (path.AccessMethod == AccessMethodIndexRef || path.AccessMethod == AccessMethodIndexEqRef) && driver.observedOuterRange(path, filters) {
			seekCost := costCtx.Cost.MemoryBlockReadCost
			if len(path.indexes) == 1 && path.indexes[0] != nil {
				seekCost = refReadCost(costCtx, driver.info, path.indexes[0], 1, !path.indexes[0].IsPrimary)
			}
			return seekCost, 1
		}
		return path.TotalCost, path.RowsExamined
	}
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		cost, _ := outerWork(path)
		return cost
	})
	if path == nil {
		return
	}
	total, examined := outerWork(path)
	if total > estimate.Root.TotalCost {
		return
	}
	t := driver.table
	outer := path.PlanNode(logicalRelationKey(t), t.RealName, t.Alias)
	boundAccessDetails(outer.Details, t.Node)
	outer.OutputRows, outer.CostRows, outer.RowsExamined = 0, 0, examined
	outer.TotalCost = total
	outer.StartupCost = math.Min(outer.StartupCost, total)
	outer.RunCost = total - outer.StartupCost
	outer.Properties.Ordering, _ = driver.ordering(path)
	filter := wrapPlanNode(outer, PlanCorrelatedSubquery, 0, 0, false)
	filter.Properties.Ordering = outer.Properties.Ordering
	filter.Details = map[string]any{"strategy": "ROW_BY_ROW", "location": "WHERE", "executions": int64(0),
		"dependent_query_block_id": query.Subqueries[0].Query.Tables[0].Node.QueryBlockID}
	limited := b.finishPostWherePlan(query, filter, driver.design, driver.options, false)
	limited.Details["processed_outer_bindings"] = int64(0)
	limited.Details["observed_prefix_hits"] = int64(0)
	limited.Details["observed_middle_misses"] = int64(0)
	limited.Details["observed_leaf_probes"] = int64(0)
	limited.Details["observed_leaf_misses"] = int64(0)
	estimate.Root = limited
	finalizePlanEstimate(estimate)
}
