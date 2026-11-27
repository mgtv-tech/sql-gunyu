package cost

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type sharedCTEMaterialization struct {
	cte      *LogicalCTE
	producer *QueryPlanEstimate
}

type joinMemoEntry struct {
	plan       *PlanNode
	confidence float64
	warnings   []string
	// A range scan cannot replace a reusable scan in MySQL's join-buffer model.
	scanAlternative *PlanNode
	// Non-nil when plan's CTE_TEMP_SCAN leaves depend on a shared CTE materialization
	// whose producer and write cost must be wrapped before final plan comparison.
	sharedCTE *sharedCTEMaterialization
}

func (b *InternalWhatIfBackend) optimizeInnerJoin(ctx context.Context, query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions) (*QueryPlanEstimate, error) {
	estimate, _, err := b.optimizeInnerJoinWithCandidates(ctx, query, design, options)
	return estimate, err
}

func (b *InternalWhatIfBackend) optimizeInnerJoinWithCandidates(ctx context.Context, query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions) (*QueryPlanEstimate, []*joinMemoEntry, error) {
	inline, candidates, err := b.optimizeInnerJoinWithCTEMode(ctx, query, design, nil, options)
	if err != nil || inline == nil || !inline.Valid {
		return inline, candidates, err
	}
	best := inline
	bestCandidates := candidates
	for _, cte := range query.CTEs {
		if cte == nil || cte.RefCount < 2 || cte.Definition == nil {
			continue
		}
		producer, err := b.Optimize(ctx, cte.Definition, design, options)
		if err != nil || producer == nil || !producer.Valid {
			continue
		}
		candidate, candEntries, err := b.optimizeInnerJoinWithCTEMode(ctx, query, design, map[string]*QueryPlanEstimate{strings.ToLower(cte.Name): producer}, options)
		if err != nil || candidate == nil || !candidate.Valid {
			continue
		}
		candidate.Root = b.wrapSharedCTEMaterialization(candidate.Root, producer, cte)
		candidate.Confidence = minFloat(candidate.Confidence, producer.Confidence)
		candidate.Warnings = uniqueCostStrings(append(candidate.Warnings, producer.Warnings...))
		finalizePlanEstimate(candidate)
		if candidate.TotalCost < best.TotalCost {
			best = candidate
			shared := &sharedCTEMaterialization{cte: cte, producer: producer}
			wrapped := make([]*joinMemoEntry, 0, len(candEntries))
			for _, entry := range candEntries {
				if entry == nil {
					continue
				}
				copyEntry := *entry
				copyEntry.sharedCTE = shared
				wrapped = append(wrapped, &copyEntry)
			}
			bestCandidates = wrapped
		}
	}
	return best, bestCandidates, nil
}

func (b *InternalWhatIfBackend) optimizeInnerJoinWithCTEMode(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, materialized map[string]*QueryPlanEstimate, options OptimizeOptions) (*QueryPlanEstimate, []*joinMemoEntry, error) {
	if query == nil || len(query.Tables) < 2 || len(query.Joins) == 0 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"INNER JOIN graph is empty"}}, nil, nil
	}
	tableCount := len(query.Tables)
	basePlans := make([]*joinMemoEntry, tableCount)
	baseRows := make([]int64, tableCount)
	baseCostRows := make([]int64, tableCount)
	for _, table := range query.Tables {
		entry, err := b.estimateJoinBaseTable(ctx, table, design, materialized, options)
		if err != nil {
			return nil, nil, err
		}
		if entry == nil || entry.plan == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("could not estimate table %s", table.RealName)}}, nil, nil
		}
		basePlans[table.ID] = entry
		baseRows[table.ID] = entry.plan.OutputRows
		baseCostRows[table.ID] = planCostRows(entry.plan)
	}

	subsetRows, cardinalityConfidence, cardinalityWarnings := b.cachedJoinSubsetRows(query, baseRows)
	subsetCostRows, _, _ := b.cachedJoinSubsetRows(query, baseCostRows)
	memo := make(map[int][]*joinMemoEntry, 1<<tableCount)
	for _, table := range query.Tables {
		mask := 1 << table.ID
		memo[mask] = []*joinMemoEntry{basePlans[table.ID]}
		if scan := basePlans[table.ID].scanAlternative; scan != nil {
			memo[mask] = append(memo[mask], &joinMemoEntry{plan: scan, confidence: basePlans[table.ID].confidence, warnings: basePlans[table.ID].warnings})
		}
		if options.WholeQueryCost && query.Root != nil && query.Root.HasOrderBy() {
			for _, ordEntry := range b.orderedJoinBaseTableEntries(query, table, design, options, basePlans[table.ID]) {
				memo[mask] = addJoinMemoCandidate(memo[mask], ordEntry)
			}
		}
	}

	fullMask := (1 << tableCount) - 1
	for size := 2; size <= tableCount; size++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		for mask := 1; mask <= fullMask; mask++ {
			if bitsSet(mask) != size {
				continue
			}
			var frontier []*joinMemoEntry
			for _, innerTable := range query.Tables {
				innerBit := 1 << innerTable.ID
				if mask&innerBit == 0 {
					continue
				}
				outerMask := mask &^ innerBit
				outers := memo[outerMask]
				if len(outers) == 0 {
					continue
				}
				predicates := connectingJoinPredicates(query.Joins, outerMask, innerTable.ID)
				if len(predicates) == 0 {
					continue
				}
				for _, outer := range outers {
					if outer == nil || outer.plan == nil {
						continue
					}
					lookup, lookupConfidence, lookupWarnings := b.parameterizedLookupPlan(innerTable, predicates, design,
						basePlans[innerTable.ID].plan, options)
					probe := joinLookupOuterPlan(outer.plan, outerMask, basePlans)
					// Native prefix calibration is distinct from repeated lookup executions.
					joinCostRows := parameterizedJoinCostRows(outer.plan, lookup, subsetCostRows[mask])
					nestedLoop := buildNestedLoopPlan(probe, lookup, subsetRows[mask], joinCostRows, predicates)
					nlEntry := &joinMemoEntry{
						plan:       nestedLoop,
						confidence: minFloat(outer.confidence, lookupConfidence, cardinalityConfidence),
						warnings:   uniqueCostStrings(append(append(append([]string(nil), outer.warnings...), lookupWarnings...), cardinalityWarnings...)),
					}
					frontier = addJoinMemoCandidate(frontier, nlEntry)

					if bka := b.buildBatchedKeyAccessPlan(outer.plan, lookup, innerTable,
						subsetRows[mask], joinCostRows, predicates, options); bka != nil {
						bkaEntry := &joinMemoEntry{
							plan:       bka,
							confidence: minFloat(outer.confidence, lookupConfidence, cardinalityConfidence, 0.72),
							warnings:   uniqueCostStrings(append(append(append([]string(nil), outer.warnings...), lookupWarnings...), cardinalityWarnings...)),
						}
						frontier = addJoinMemoCandidate(frontier, bkaEntry)
					}

					if hasEquiJoinPredicate(predicates) && b.allowsHashJoin(query) {
						// Keep both access classes: the locally cheaper range can be
						// much more expensive when repeated by a join-buffer plan.
						for _, inner := range memo[innerBit] {
							hashJoin := b.buildInnerHashJoinPlan(outer.plan, inner.plan,
								subsetRows[mask], subsetCostRows[mask], predicates, options)
							hashEntry := &joinMemoEntry{
								plan:       hashJoin,
								confidence: minFloat(outer.confidence, basePlans[innerTable.ID].confidence, cardinalityConfidence),
								warnings:   uniqueCostStrings(append(append(append([]string(nil), outer.warnings...), basePlans[innerTable.ID].warnings...), cardinalityWarnings...)),
							}
							if hashJoin.Details["cost_accounting"] == RecommendationModelVersion {
								hashEntry.warnings = append(hashEntry.warnings, innerHashWorkWarning)
							}
							frontier = addJoinMemoCandidate(frontier, hashEntry)
						}
					}
				}
			}
			if len(frontier) > 0 {
				memo[mask] = frontier
			}
		}
	}

	best, root := b.cheapestJoinMemoEntryWithRootOperatorsAndOptions(query, memo[fullMask], design, options)
	if best == nil || best.plan == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"no connected INNER JOIN plan could be constructed"}}, nil, nil
	}
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: best.confidence, Warnings: best.warnings}
	finalizePlanEstimate(estimate)
	return estimate, memo[fullMask], nil
}

func tableOwnsAllOrderByColumns(query *LogicalQuery, table *LogicalTable) bool {
	if query == nil || table == nil {
		return false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 {
		return false
	}
	names := make(map[string][]int, len(query.Tables)*2)
	for _, t := range query.Tables {
		names[t.Alias] = append(names[t.Alias], t.ID)
		if t.RealName != t.Alias {
			names[t.RealName] = append(names[t.RealName], t.ID)
		}
	}
	for _, item := range stmt.OrderBy.Items {
		col, ok := item.Expr.(*parser.ColumnNameExpr)
		if !ok {
			return false
		}
		ref, err := resolveLogicalColumn(col.Name, names)
		if err != nil || ref.TableID != table.ID {
			return false
		}
	}
	return true
}

func (b *InternalWhatIfBackend) orderedJoinBaseTableEntries(query *LogicalQuery, table *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions, base *joinMemoEntry) []*joinMemoEntry {
	if table == nil || table.SourceQuery != nil || table.Node == nil || base == nil || !tableOwnsAllOrderByColumns(query, table) {
		return nil
	}
	info := b.tableInfoForLogical(table)
	if info == nil || !info.HasStats() || info.GetTableRows() <= 0 {
		return nil
	}
	scopedInfo, pruning, err := scopeTableInfoForPartitions(table.Node, info)
	if err != nil {
		return nil
	}
	info = scopedInfo
	tableKey := logicalRelationKey(table)
	tableInfos := tableInfoMapWithScopedTable(b.TableInfos, tableKey, b.tableInfoForLogical(table), info)
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	paths := enumerateAccessPathsWithCache(b.DBCtx, resolved.Indexes, table.Node,
		TableInfoMap{TableInfos: tableInfos}, &AccessPathOptions{RequireIndex: resolved.Force, WholeQueryCost: options.WholeQueryCost}, b.SampleMatchCache())
	var ordered []*joinMemoEntry
	for _, path := range paths {
		if path == nil || path.TotalCost <= 0 || len(path.UsedIndexes) != 1 {
			continue
		}
		ordering, mixedOrder, fixedCols := joinAccessOrdering(table, path, info, pruning)
		if len(ordering) == 0 && len(fixedCols) == 0 {
			continue
		}
		plan := path.PlanNode(tableKey, table.RealName, table.Alias)
		boundAccessDetails(plan.Details, table.Node)
		plan.Properties.Ordering = ordering
		if mixedOrder {
			plan.Details["mixed_order_directions"] = true
		}
		if len(fixedCols) > 0 {
			plan.Details["fixed_order_columns"] = fixedCols
		}
		addPartitionDetails(plan.Details, pruning)
		if _, ok := orderedJoinPlan(query, plan, design, options); !ok {
			continue
		}
		ordered = addJoinMemoCandidate(ordered, &joinMemoEntry{
			plan:       plan,
			confidence: base.confidence,
			warnings:   base.warnings,
		})
	}
	return ordered
}

func addJoinMemoCandidate(frontier []*joinMemoEntry, candidate *joinMemoEntry) []*joinMemoEntry {
	if candidate == nil || candidate.plan == nil {
		return frontier
	}
	candidateRows := planCostRows(candidate.plan)
	// Decide dominance before compacting the shared slice. A later dominator
	// must not leave earlier frontier entries overwritten on the return path.
	for _, existing := range frontier {
		if existing != nil && existing.plan != nil &&
			sameJoinOrdering(existing.plan.Properties.Ordering, candidate.plan.Properties.Ordering) &&
			existing.plan.TotalCost <= candidate.plan.TotalCost && planCostRows(existing.plan) <= candidateRows {
			return frontier
		}
	}
	kept := frontier[:0]
	for _, existing := range frontier {
		if existing == nil || existing.plan == nil {
			continue
		}
		if !sameJoinOrdering(existing.plan.Properties.Ordering, candidate.plan.Properties.Ordering) {
			kept = append(kept, existing)
			continue
		}
		existingRows := planCostRows(existing.plan)
		if candidate.plan.TotalCost <= existing.plan.TotalCost && candidateRows <= existingRows {
			continue
		}
		kept = append(kept, existing)
	}
	return append(kept, candidate)
}

func (b *InternalWhatIfBackend) cheapestJoinMemoEntryWithRootOperators(query *LogicalQuery,
	entries []*joinMemoEntry, design *PhysicalDesign) (*joinMemoEntry, *PlanNode) {
	return b.cheapestJoinMemoEntryWithRootOperatorsAndOptions(query, entries, design, DefaultGlobalOptimizeOptions())
}

func (b *InternalWhatIfBackend) cheapestJoinMemoEntryWithRootOperatorsAndOptions(query *LogicalQuery,
	entries []*joinMemoEntry, design *PhysicalDesign, options OptimizeOptions) (*joinMemoEntry, *PlanNode) {
	var best *joinMemoEntry
	var bestRoot *PlanNode
	for _, entry := range entries {
		if entry == nil || entry.plan == nil {
			continue
		}
		root := b.applyJoinRootOperatorsWithOptions(query, entry.plan, design, options)
		if bestRoot == nil || root.TotalCost < bestRoot.TotalCost {
			best, bestRoot = entry, root
		}
	}
	return best, bestRoot
}

func (b *InternalWhatIfBackend) estimateJoinBaseTable(ctx context.Context, table *LogicalTable,
	design *PhysicalDesign, materialized map[string]*QueryPlanEstimate,
	options OptimizeOptions) (*joinMemoEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if table.SourceQuery != nil {
		if table.DerivedName != "" {
			return b.estimateDerivedRelation(ctx, table, design, options)
		}
		if producer := materialized[strings.ToLower(table.CTEName)]; producer != nil {
			model := NewCostContext(b.DBCtx).Cost
			readCost := float64(producer.OutputRows) * model.MemoryTempTableRowCost
			plan := &PlanNode{
				Operator:     PlanTableScan,
				RunCost:      readCost,
				TotalCost:    readCost,
				OutputRows:   producer.OutputRows,
				CostRows:     planCostRows(producer.Root),
				RowsExamined: producer.OutputRows,
				Details: map[string]any{
					"table": table.CTEName, "alias": table.Alias,
					"access_method": "CTE_TEMP_SCAN", "cte_consumer": true,
				},
				Pipeline: true,
			}
			return &joinMemoEntry{plan: plan, confidence: producer.Confidence, warnings: producer.Warnings}, nil
		}
		source, err := b.Optimize(ctx, table.SourceQuery, design, options)
		if err != nil || source == nil || !source.Valid || source.Root == nil {
			return nil, err
		}
		plan := &PlanNode{
			Operator:     PlanCTEInline,
			Children:     []*PlanNode{source.Root},
			StartupCost:  source.StartupCost,
			RunCost:      math.Max(source.TotalCost-source.StartupCost, 0),
			TotalCost:    source.TotalCost,
			OutputRows:   source.OutputRows,
			CostRows:     planCostRows(source.Root),
			RowsExamined: source.RowsExamined,
			UsedIndexes:  append([]IndexRef(nil), source.UsedIndexes...),
			Details:      map[string]any{"table": table.CTEName, "alias": table.Alias, "cte": table.CTEName, "strategy": "INLINE"},
			Pipeline:     source.Root.Pipeline,
		}
		return &joinMemoEntry{plan: plan, confidence: source.Confidence, warnings: source.Warnings}, nil
	}
	cacheKey := b.joinAccessPathCacheKey(table, design, options.PlanConstraints)
	if cacheKey != "" && options.WholeQueryCost {
		cacheKey += ":whole-work"
	}
	if cached, ok := b.getJoinAccessPath(cacheKey); ok {
		return cached, nil
	}
	info := b.tableInfoForLogical(table)
	if info == nil || !info.HasStats() || info.GetTableRows() <= 0 {
		return nil, nil
	}
	scopedInfo, pruning, err := scopeTableInfoForPartitions(table.Node, info)
	if err != nil {
		return nil, err
	}
	info = scopedInfo
	tableKey := logicalRelationKey(table)
	tableInfos := tableInfoMapWithScopedTable(b.TableInfos, tableKey, b.tableInfoForLogical(table), info)
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil, err
	}
	paths := enumerateAccessPathsWithCache(b.DBCtx, resolved.Indexes, table.Node,
		TableInfoMap{TableInfos: tableInfos}, &AccessPathOptions{RequireIndex: resolved.Force, WholeQueryCost: options.WholeQueryCost}, b.SampleMatchCache())
	path := BestAccessPath(paths)
	if path == nil || path.TotalCost <= 0 {
		return nil, nil
	}
	plan := path.PlanNode(tableKey, table.RealName, table.Alias)
	boundAccessDetails(plan.Details, table.Node)
	var mixedOrder bool
	var fixedCols []string
	plan.Properties.Ordering, mixedOrder, fixedCols = joinAccessOrdering(table, path, info, pruning)
	if mixedOrder {
		plan.Details["mixed_order_directions"] = true
	}
	if len(fixedCols) > 0 {
		plan.Details["fixed_order_columns"] = fixedCols
	}
	addPartitionDetails(plan.Details, pruning)
	var scanAlternative *PlanNode
	if path.AccessMethod == AccessMethodIndexRangeScan {
		for _, alternative := range paths {
			if accessPathIdentity(alternative) == accessPathIdentity(path) {
				continue
			}
			if alternative.AccessMethod != AccessMethodTableScan && alternative.AccessMethod != AccessMethodIndexScan {
				continue
			}
			if scanAlternative == nil || alternative.TotalCost < scanAlternative.TotalCost {
				scanAlternative = alternative.PlanNode(tableKey, table.RealName, table.Alias)
				boundAccessDetails(scanAlternative.Details, table.Node)
				var altMixedOrder bool
				var altFixedCols []string
				scanAlternative.Properties.Ordering, altMixedOrder, altFixedCols = joinAccessOrdering(table, alternative, info, pruning)
				if altMixedOrder {
					scanAlternative.Details["mixed_order_directions"] = true
				}
				if len(altFixedCols) > 0 {
					scanAlternative.Details["fixed_order_columns"] = altFixedCols
				}
				addPartitionDetails(scanAlternative.Details, pruning)
			}
		}
	}
	confidence := 0.65
	warnings := []string{fmt.Sprintf("table %s cardinality uses heuristic predicate estimates", table.Alias)}
	if info.HasPageSamples() || len(info.GetHistogram()) > 0 {
		confidence = 0.8
		warnings = nil
	}
	if pruning.Warning != "" {
		warnings = append(warnings, pruning.Warning)
		confidence = math.Min(confidence, 0.75)
	}
	if len(path.Warnings) > 0 {
		warnings = append(warnings, path.Warnings...)
		confidence = math.Min(confidence, 0.5)
	}
	warnings = append(warnings, resolved.Warnings...)
	entry := &joinMemoEntry{plan: plan, confidence: confidence, warnings: warnings, scanAlternative: scanAlternative}
	b.putJoinAccessPath(cacheKey, entry)
	return entry, nil
}

// joinLookupOuterPlan uses one reference access estimate for nested-loop lookup
// counts across a base relation's scan alternatives. Native join-buffer pricing
// and BKA calibration retain their original estimates; only NL gets a copy.
func joinLookupOuterPlan(plan *PlanNode, mask int, bases []*joinMemoEntry) *PlanNode {
	if mask == 0 || mask&(mask-1) != 0 {
		return plan
	}
	for id, base := range bases {
		if mask == 1<<id && plan.CostRows != base.plan.CostRows {
			result := clonePlanNode(plan)
			result.CostRows = base.plan.CostRows
			return result
		}
	}
	return plan
}

func (b *InternalWhatIfBackend) estimateDerivedRelation(ctx context.Context, table *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions) (*joinMemoEntry, error) {
	producer, err := b.Optimize(ctx, table.SourceQuery, design, options)
	if err != nil || producer == nil || !producer.Valid || producer.Root == nil {
		return nil, err
	}
	if options.WholeQueryCost {
		model := NewCostContext(b.DBCtx).Cost
		rows := producer.OutputRows
		writeCost := model.MemoryTempTableCreateCost + float64(rows)*model.MemoryTempTableRowCost
		if producer.Root.Operator == PlanUnionDistinct && producer.Root.Properties.Materialized {
			// The UNION temporary result is the derived relation's storage.
			writeCost = 0
		}
		readCost := float64(rows) * model.MemoryTempTableRowCost
		startup := producer.TotalCost + writeCost
		examined := producer.RowsExamined
		if examined > math.MaxInt64-rows {
			examined = math.MaxInt64
		} else {
			examined += rows
		}
		plan := &PlanNode{
			Operator: PlanDerivedScan, Children: []*PlanNode{producer.Root},
			StartupCost: startup, RunCost: readCost, TotalCost: startup + readCost,
			OutputRows: rows, CostRows: rows,
			RowsExamined: examined,
			Properties:   PhysicalProperties{Materialized: true},
			UsedIndexes:  append([]IndexRef(nil), producer.UsedIndexes...), Pipeline: true,
			Details: map[string]any{"table": table.DerivedName, "alias": table.Alias,
				"strategy": "MATERIALIZED", "materialized_rows": rows,
				"producer_cost": producer.TotalCost, "write_cost": writeCost, "read_cost": readCost,
				"cost_accounting": "WHOLE_QUERY_WORK_V1", "storage_assumption": "in_memory_no_spill"},
		}
		warnings := append(append([]string(nil), producer.Warnings...), "derived materialization assumes memory residency; spill and row-width costs are not calibrated")
		return &joinMemoEntry{plan: plan, confidence: minFloat(producer.Confidence, 0.65), warnings: warnings}, nil
	}
	rows := maxInt64(planCostRows(producer.Root), 1)
	readCost := float64(rows) * NewCostContext(b.DBCtx).Cost.MemoryTempTableRowCost
	plan := &PlanNode{
		Operator:     PlanDerivedScan,
		Children:     []*PlanNode{producer.Root},
		RunCost:      readCost,
		TotalCost:    readCost,
		OutputRows:   maxInt64(producer.OutputRows, 1),
		CostRows:     rows,
		RowsExamined: rows,
		Properties:   PhysicalProperties{Materialized: true},
		UsedIndexes:  append([]IndexRef(nil), producer.UsedIndexes...),
		Details: map[string]any{
			"table": table.DerivedName, "alias": table.Alias,
			"strategy": "MATERIALIZED", "materialized_rows": rows,
			"cost_accounting": "MYSQL_ROOT_EXCLUDES_DERIVED_PRODUCER",
		},
		Pipeline: true,
	}
	return &joinMemoEntry{plan: plan, confidence: producer.Confidence, warnings: producer.Warnings}, nil
}

func (b *InternalWhatIfBackend) wrapSharedCTEMaterialization(joinRoot *PlanNode,
	producer *QueryPlanEstimate, cte *LogicalCTE) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	writeCost := model.MemoryTempTableCreateCost + float64(producer.OutputRows)*model.MemoryTempTableRowCost
	total := joinRoot.TotalCost + producer.TotalCost + writeCost
	startup := producer.TotalCost + writeCost + joinRoot.StartupCost
	return &PlanNode{
		Operator:     PlanCTEMaterialize,
		Children:     []*PlanNode{joinRoot, producer.Root},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   joinRoot.OutputRows,
		RowsExamined: clampRows(float64(joinRoot.RowsExamined) + float64(producer.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(joinRoot.UsedIndexes, producer.UsedIndexes),
		Details:      map[string]any{"cte": cte.Name, "strategy": "SHARED_MATERIALIZATION", "ref_count": cte.RefCount},
		Pipeline:     false,
	}
}

func (b *InternalWhatIfBackend) tableInfoForRelation(key explain.RelationKey, names ...string) *db.TableInfo {
	if b == nil {
		return nil
	}
	if info := b.TableInfos[key]; info != nil {
		return info
	}
	if key.Database != "" {
		return nil
	}
	return uniqueTableInfoByName(b.TableInfos, append([]string{key.Table}, names...)...)
}

func (b *InternalWhatIfBackend) tableInfoForLogical(table *LogicalTable) *db.TableInfo {
	if table == nil {
		return nil
	}
	return b.tableInfoForRelation(logicalRelationKey(table), table.RealName, table.Alias)
}

func (b *InternalWhatIfBackend) tableInfoForVirtual(table *explain.VirtualTable) *db.TableInfo {
	if table == nil {
		return nil
	}
	return b.tableInfoForRelation(physicalRelationKey(table), table.GetRealNameO(), table.GetRealNameL(), table.GetNameL())
}

func (b *InternalWhatIfBackend) tableInfoForName(name string) *db.TableInfo {
	if b == nil {
		return nil
	}
	return uniqueTableInfoByName(b.TableInfos, name)
}

func (b *InternalWhatIfBackend) estimateJoinSubsetRows(query *LogicalQuery, baseRows []int64) (map[int]int64, float64, []string) {
	tableCount := len(query.Tables)
	fullMask := (1 << tableCount) - 1
	rowsByMask := make(map[int]int64, fullMask)
	confidence := 1.0
	var warnings []string
	type predicateEstimate struct {
		predicate   LogicalJoinPredicate
		selectivity float64
	}
	predicates := make([]predicateEstimate, 0, len(query.Joins))
	for _, predicate := range query.Joins {
		if !isEquiJoinPredicate(predicate) {
			confidence = minFloat(confidence, 0.45)
			warnings = append(warnings, fmt.Sprintf("non-equality JOIN predicate %s uses heuristic selectivity", joinPredicateDetail(predicate)))
			predicates = append(predicates, predicateEstimate{predicate: predicate, selectivity: nonEquiJoinSelectivity(predicate.Op)})
			continue
		}
		leftNDV, leftConfidence, leftWarning := b.columnNDV(query.Tables[predicate.Left.TableID], predicate.Left.Column)
		rightNDV, rightConfidence, rightWarning := b.columnNDV(query.Tables[predicate.Right.TableID], predicate.Right.Column)
		confidence = minFloat(confidence, leftConfidence, rightConfidence)
		if leftWarning != "" {
			warnings = append(warnings, leftWarning)
		}
		if rightWarning != "" {
			warnings = append(warnings, rightWarning)
		}
		denominator := math.Max(leftNDV, rightNDV)
		if denominator < 1 {
			denominator = 1
		}
		predicates = append(predicates, predicateEstimate{predicate: predicate, selectivity: 1 / denominator})
	}
	for mask := 1; mask <= fullMask; mask++ {
		rows := float64(1)
		for tableID, base := range baseRows {
			if mask&(1<<tableID) != 0 {
				rows *= float64(base)
			}
		}
		for _, estimate := range predicates {
			leftBit := 1 << estimate.predicate.Left.TableID
			rightBit := 1 << estimate.predicate.Right.TableID
			if mask&leftBit != 0 && mask&rightBit != 0 {
				rows *= estimate.selectivity
			}
		}
		if rows == 0 {
			rowsByMask[mask] = 0
		} else {
			rowsByMask[mask] = clampRows(rows)
		}
	}
	return rowsByMask, confidence, uniqueCostStrings(warnings)
}

func columnAllowsDenseIntegerBound(info *db.TableInfo, colNameL string, colStats *db.ColumnStats) bool {
	if info != nil {
		if colMeta := info.GetColumn(colNameL); colMeta != nil && colMeta.DataType != "" {
			return colMeta.GetType() == db.ColumnDataTypeInt
		}
	}
	if colStats != nil && colStats.DataType != "" {
		base := strings.ToLower(strings.TrimSpace(colStats.DataType))
		if idx := strings.IndexAny(base, "( "); idx >= 0 {
			base = base[:idx]
		}
		switch base {
		case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
			return true
		default:
			return false
		}
	}
	return true
}

func (b *InternalWhatIfBackend) columnNDV(table *LogicalTable, column string) (float64, float64, string) {
	info := b.tableInfoForLogical(table)
	if info == nil && table.SourceQuery != nil {
		info, column = b.resolveCTEOutputColumn(table, column)
	}
	if info == nil {
		return 1, 0.2, fmt.Sprintf("statistics for %s.%s are unavailable", table.Alias, column)
	}
	colL := strings.ToLower(column)
	tableRows := info.GetTableRows()
	if stats := info.GetColumnStats(colL); stats != nil && stats.DistinctCount > 0 {
		ndv := stats.DistinctCount
		if tableRows > 0 && ndv > tableRows {
			ndv = tableRows
		}
		if columnAllowsDenseIntegerBound(info, colL, stats) {
			if bound, ok := denseIntegerCardinalityBound(stats.MinValue, stats.MaxValue, ndv, tableRows); ok {
				ndv = minInt64(ndv, bound)
			}
		}
		return float64(ndv), 0.85, ""
	}
	for _, index := range info.GetVirtualIndexes() {
		if index == nil || len(index.ColumnsL) == 0 || !strings.EqualFold(index.ColumnsL[0], column) || index.Statistics == nil {
			continue
		}
		cardinality := index.Statistics.Cardinality
		if len(index.Statistics.PrefixCardinalities) > 0 {
			cardinality = index.Statistics.PrefixCardinalities[0]
		}
		if cardinality > 0 {
			if tableRows > 0 && cardinality > tableRows {
				cardinality = tableRows
			}
			if colStats := info.GetColumnStats(colL); colStats != nil && columnAllowsDenseIntegerBound(info, colL, colStats) {
				if bound, ok := denseIntegerCardinalityBound(colStats.MinValue, colStats.MaxValue, cardinality, tableRows); ok {
					cardinality = minInt64(cardinality, bound)
				}
			}
			return float64(cardinality), 0.75, ""
		}
	}
	defaultNDV := math.Max(math.Sqrt(float64(tableRows)), 1)
	return defaultNDV, 0.4, fmt.Sprintf("NDV for %s.%s uses sqrt(rows) fallback", table.Alias, column)
}

func (b *InternalWhatIfBackend) resolveCTEOutputColumn(table *LogicalTable, column string) (*db.TableInfo, string) {
	if table == nil || table.Node == nil {
		return nil, column
	}
	field := table.Node.AvailableColumns.FindFirstByColName(strings.ToLower(column))
	if field != nil && field.Column != nil {
		physicalTable := firstNonEmptyCostString(
			field.Column.GetOriginalTableNameL(),
			field.Column.GetResolvedPhysicalTableNameL(),
		)
		physicalColumn := field.Column.GetColumnNameL()
		if info := b.tableInfoForName(physicalTable); info != nil {
			return info, physicalColumn
		}
	}
	if len(table.SourceQuery.Tables) == 1 {
		source := table.SourceQuery.Tables[0]
		if info := b.tableInfoForLogical(source); info != nil {
			return info, column
		}
	}
	return nil, column
}

func firstNonEmptyCostString(values ...string) string {
	for _, value := range values {
		if value = strings.ToLower(strings.TrimSpace(value)); value != "" {
			return value
		}
	}
	return ""
}

func (b *InternalWhatIfBackend) parameterizedLookupPlan(table *LogicalTable, predicates []LogicalJoinPredicate,
	design *PhysicalDesign, base *PlanNode, options OptimizeOptions) (*PlanNode, float64, []string) {
	return b.parameterizedLookupPlanWithResiduals(table, predicates, nil, design, base, options)
}

func (b *InternalWhatIfBackend) parameterizedLookupPlanWithResiduals(table *LogicalTable, predicates []LogicalJoinPredicate,
	residuals []LogicalJoinResidual, design *PhysicalDesign, base *PlanNode,
	options OptimizeOptions) (*PlanNode, float64, []string) {
	lookup, confidence, warnings, unconditioned := b.chooseParameterizedLookup(table, predicates, residuals, design, base, options, 0, nil)
	if unconditioned && lookup != nil {
		if lookup.Details == nil {
			lookup.Details = make(map[string]any)
		}
		lookup.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}
	return lookup, confidence, warnings
}

// finish prices the remaining scalar-query operators for each eligible ref.
// The last result identifies a fanout estimated without the distribution of
// the actual supplier bindings.
func (b *InternalWhatIfBackend) chooseParameterizedLookup(table *LogicalTable, predicates []LogicalJoinPredicate,
	residuals []LogicalJoinResidual, design *PhysicalDesign, base *PlanNode, options OptimizeOptions,
	minPrefix int, finish func(*PlanNode, *db.VirtualIndex, map[string]bool) *PlanNode) (*PlanNode, float64, []string, bool) {
	return b.chooseBoundRef(table, predicates, residuals, design, base, options, minPrefix, finish, nil)
}

func (b *InternalWhatIfBackend) chooseBoundRef(table *LogicalTable, predicates []LogicalJoinPredicate,
	residuals []LogicalJoinResidual, design *PhysicalDesign, base *PlanNode, options OptimizeOptions,
	minPrefix int, finish func(*PlanNode, *db.VirtualIndex, map[string]bool) *PlanNode, supplied map[string]float64) (*PlanNode, float64, []string, bool) {
	return b.chooseBoundRefWithWidth(table, predicates, residuals, design, base, options, minPrefix, finish, supplied, false)
}

func (b *InternalWhatIfBackend) chooseBoundRefWithWidth(table *LogicalTable, predicates []LogicalJoinPredicate,
	residuals []LogicalJoinResidual, design *PhysicalDesign, base *PlanNode, options OptimizeOptions,
	minPrefix int, finish func(*PlanNode, *db.VirtualIndex, map[string]bool) *PlanNode, supplied map[string]float64, requireFullWidth bool) (*PlanNode, float64, []string, bool) {
	const (
		lookupConfidenceIndexResolutionError = 0.3
		lookupConfidenceBasePlanFallback     = 0.55
		lookupConfidenceIndexPathSelected    = 0.75
	)

	tableKey := logicalRelationKey(table)
	info := b.tableInfoForLogical(table)
	joinColumns := make(map[string]bool)
	constantColumns := make(map[string]bool)
	localColumns := make(map[string]bool)
	parameterizedBy := make([]string, 0, len(predicates))
	for _, predicate := range predicates {
		if !isEquiJoinPredicate(predicate) {
			continue
		}
		inner, outer := predicate.Right, predicate.Left
		if predicate.Left.TableID == table.ID {
			inner, outer = predicate.Left, predicate.Right
		}
		parameterizedBy = append(parameterizedBy, outer.Table+"."+outer.Column)
		if options.WholeQueryCost && predicate.Op == parser.OpNullEQ && (info == nil || info.GetColumn(inner.Column) == nil || info.GetColumn(inner.Column).IsNullable) {
			// A NULL supplier can match every NULL in a nullable UNIQUE key.
			// This lookup model does not know the supplier's NULL frequency.
			continue
		}
		joinColumns[inner.Column] = true
	}
	for _, residual := range residuals {
		column, ok := residualEqualityColumnForTable(residual, table.ID)
		if ok {
			constantColumns[column] = true
		}
	}
	// A ref lookup binds one key tuple. Constants from separate OR branches
	// cannot be combined into that tuple without dropping qualifying rows.
	if table.Node != nil && table.Node.GetWhereDNF() != nil && len(table.Node.GetWhereDNF().Conjuncts) == 1 {
		for _, conjunct := range table.Node.GetWhereDNF().Conjuncts {
			if conjunct == nil || conjunct.OpConditions == nil {
				continue
			}
			for _, condition := range conjunct.OpConditions.Data() {
				if condition == nil || condition.Code != explain.OpConditionCodeEq {
					continue
				}
				column := strings.ToLower(condition.ColumnL)
				if options.WholeQueryCost && condition.Value == nil && !joinColumns[column] {
					// With no literal or bound parameter there is no probe value.
					// The DNF's first operand may even belong to the supplier.
					continue
				}
				localColumns[column] = true
				if !numericComparisonOnStringKey(info, column, condition.Value) {
					constantColumns[column] = true
				}
			}
		}
	}

	var bestIndex *db.VirtualIndex
	var bestPlan *PlanNode
	var bestUnconditioned bool
	classicBestRows := math.Inf(1)
	var costCtx *CostContext
	_, tableDesign := design.tableDesign(tableKey)
	resolved, resolveErr := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if resolveErr != nil {
		return base, lookupConfidenceIndexResolutionError, []string{resolveErr.Error()}, false
	}
	for _, index := range resolved.Indexes {
		if index == nil || len(index.ColumnsL) == 0 || (!joinColumns[index.ColumnsL[0]] && !constantColumns[index.ColumnsL[0]]) {
			continue
		}
		prefix := 0
		for prefix < len(index.ColumnsL) && (joinColumns[index.ColumnsL[prefix]] || constantColumns[index.ColumnsL[prefix]]) {
			if options.WholeQueryCost && info != nil {
				if requireFullWidth {
					if !info.IndexPartCoversValue(index, prefix) {
						break
					}
				} else if order := index.PartOrder(prefix); order.WidthKnown && !order.FullWidth {
					break
				}
			}
			prefix++
		}
		if prefix < minPrefix || !indexPrefixHasJoinColumn(index, prefix, joinColumns) {
			continue
		}
		var fanout refFanout
		if options.WholeQueryCost {
			fanout = refPrefixFanout(info, index, prefix)
			if tableDesign != nil {
				fanout = equivalentRefFanout(info, index, prefix, tableDesign, fanout)
			}
			if n, known := supplied[index.ColumnsL[0]]; known && prefix == 1 && fanout.basis != "unique_equality" && info.IndexPartCoversValue(index, 0) {
				fanout = refFanout{n, 1, "bound_value_histogram"}
			}
		} else {
			// EXPLAIN calibration includes the supplier's leading prefix.
			// Its per-row estimates are separate from whole-query ref work.
			nativePrefix := prefix
			for i, column := range index.ColumnsL[:prefix] {
				if joinColumns[column] {
					nativePrefix = i + 1
				}
			}
			fanout = refFanout{float64(classicRowsPerLookup(info, index, nativePrefix)), nativePrefix, "classic_ref_calibration"}
			if finish == nil && fanout.mean >= classicBestRows {
				continue
			}
		}
		if costCtx == nil {
			costCtx = b.newCostContext()
			costCtx.wholeQueryCost = options.WholeQueryCost
		}
		candidate := parameterizedIndexLookup(costCtx, table, info, index, fanout, prefix, parameterizedBy, constantColumns, localColumns)
		candidateUnconditioned := options.WholeQueryCost &&
			candidate.Details["access_method"] == string(AccessMethodIndexRef) &&
			candidate.Details["ref_fanout_basis"] != "bound_value_histogram"
		if finish != nil {
			fixed := fixedOrderColumns(table.Node, info)
			if fixed == nil {
				fixed = make(map[string]bool)
			}
			for column := range joinColumns {
				fixed[column] = true
			}
			candidate = finish(candidate, index, fixed)
		}
		if bestPlan == nil || !options.WholeQueryCost && finish == nil || candidate.TotalCost < bestPlan.TotalCost ||
			(candidate.TotalCost == bestPlan.TotalCost && preferEqualCostLookup(index, bestIndex)) {
			bestPlan, bestIndex, bestUnconditioned = candidate, index, candidateUnconditioned
			classicBestRows = fanout.mean
		}
	}

	if finish != nil {
		if bestPlan != nil && (resolved.Force || bestPlan.TotalCost < base.TotalCost) {
			return bestPlan, lookupConfidenceIndexPathSelected, nil, bestUnconditioned
		}
		return base, lookupConfidenceBasePlanFallback, nil, false
	}

	if bestIndex == nil {
		warning := fmt.Sprintf("JOIN inner table %s has no parameterized index path", table.Alias)
		if len(joinColumns) == 0 {
			warning = fmt.Sprintf("JOIN inner table %s has no equality predicate for parameterized lookup", table.Alias)
		}
		return &PlanNode{
			Operator:     PlanParameterizedLookup,
			Children:     []*PlanNode{base},
			StartupCost:  base.StartupCost,
			RunCost:      base.RunCost,
			TotalCost:    base.TotalCost,
			OutputRows:   base.OutputRows,
			CostRows:     planCostRows(base),
			RowsExamined: base.RowsExamined,
			Properties:   PhysicalProperties{ParameterizedBy: parameterizedBy},
			UsedIndexes:  append([]IndexRef(nil), base.UsedIndexes...),
			Details: boundAccessDetails(map[string]any{
				"database": tableKey.Database, "table": table.RealName, "alias": table.Alias,
				"access_method": string(AccessMethodTableScan),
			}, table.Node),
			Pipeline: true,
		}, lookupConfidenceBasePlanFallback, []string{warning}, false
	}
	return bestPlan, lookupConfidenceIndexPathSelected, nil, bestUnconditioned
}

func preferEqualCostLookup(index, current *db.VirtualIndex) bool {
	if index.Exist != current.Exist {
		return index.Exist
	}
	return index.Name < current.Name
}

func parameterizedIndexLookupWithModel(model *costModel, table *LogicalTable, info *db.TableInfo,
	bestIndex *db.VirtualIndex, bestRows int64, bestPrefix int, parameterizedBy []string,
	constantColumns, localColumns map[string]bool) *PlanNode {
	return parameterizedIndexLookup(&CostContext{Cost: model}, table, info, bestIndex, refFanout{float64(bestRows), bestPrefix, "unique_equality"},
		bestPrefix, parameterizedBy, constantColumns, localColumns)
}

func parameterizedIndexLookup(ctx *CostContext, table *LogicalTable, info *db.TableInfo, bestIndex *db.VirtualIndex,
	fanout refFanout, equalityPrefix int, parameterizedBy []string, constantColumns, localColumns map[string]bool) *PlanNode {
	tableKey := logicalRelationKey(table)
	bestPrefix := equalityPrefix
	rows := fanout.mean
	if sel, ok := parameterizedRangeSuffixSelectivity(table, bestIndex, equalityPrefix, info, ctx.sampleMatchCache()); ok {
		rows = math.Max(1, rows*sel)
		if !ctx.wholeQueryCost {
			rows = math.Ceil(rows)
		}
		bestPrefix++
	}
	localPredicatesCovered := true
	for column := range localColumns {
		covered := false
		for position := 0; position < bestPrefix && position < len(bestIndex.ColumnsL); position++ {
			if bestIndex.ColumnsL[position] == column && (info == nil || info.IndexPartCoversValue(bestIndex, position)) {
				covered = true
				break
			}
		}
		if !covered {
			localPredicatesCovered = false
			break
		}
	}

	method := AccessMethodIndexRef
	if fanout.basis == "unique_equality" || !ctx.wholeQueryCost && bestIndex.IsUnique && bestPrefix == len(bestIndex.ColumnsL) {
		method = AccessMethodIndexEqRef
		rows = 1
	}
	covered := ctx.wholeQueryCost && info != nil && coveringIndexColumns(table.Node, bestIndex, info, true)
	readCost := refReadCost(ctx, info, bestIndex, math.Max(1, rows), covered)
	totalCost := readCost + rows*ctx.Cost.RowEvaluateCost
	startup := math.Min(readCost, ctx.Cost.MemoryBlockReadCost)
	runCost := totalCost - startup
	bestRows := roundedRefRows(rows)
	produced := bestRows
	if rows == 0 {
		produced = 0
	}
	plan := &PlanNode{
		Operator:     PlanParameterizedLookup,
		StartupCost:  startup,
		RunCost:      runCost,
		TotalCost:    totalCost,
		OutputRows:   produced,
		CostRows:     produced,
		RowsExamined: bestRows,
		Properties:   PhysicalProperties{ParameterizedBy: parameterizedBy},
		UsedIndexes:  []IndexRef{{Relation: tableKey, Table: table.RealName, Name: bestIndex.Name}},
		Details: boundAccessDetails(map[string]any{
			"database":                 tableKey.Database,
			"table":                    table.RealName,
			"alias":                    table.Alias,
			"access_method":            string(method),
			"index_used":               bestIndex.Name,
			"matched_prefix":           bestPrefix,
			"constant_keys":            sortedStringKeys(constantColumns),
			"local_predicates_covered": localPredicatesCovered,
		}, table.Node),
		Pipeline: true,
	}
	if ctx.wholeQueryCost {
		plan.Details["equality_prefix"] = equalityPrefix
		plan.Details["statistics_prefix"] = fanout.prefix
		plan.Details["ref_fanout_basis"] = fanout.basis
		plan.Details["mean_rows_per_key"] = fanout.mean
		plan.Details["ref_read_cost"] = readCost
		plan.Details["covering"] = covered
	}
	return plan
}

func parameterizedRangeSuffixSelectivity(table *LogicalTable, index *db.VirtualIndex, prefix int,
	info *db.TableInfo, sampleCache *db.SampleMatchCache) (float64, bool) {
	if table == nil || table.Node == nil || index == nil || info == nil || prefix < 0 || prefix >= len(index.ColumnsL) {
		return 0, false
	}
	column := index.ColumnsL[prefix]
	dnf := table.Node.GetWhereDNF()
	// A range suffix must constrain every row admitted by the predicate, not
	// just the first disjunct. Multi-range parameterized probes are not modeled.
	if dnf == nil || len(dnf.Conjuncts) != 1 {
		return 0, false
	}
	for _, conjunct := range dnf.Conjuncts {
		conditions := conjunctConditionsForColumn(conjunct, index.TableL, column, explain.OpConditionCodeRange)
		if len(conditions) == 0 {
			continue
		}
		hasConstantBound := false
		for _, condition := range conditions {
			if condition == nil || condition.Expr == nil {
				continue
			}
			lower, upper, _, _ := rangeBoundsForOpCondition(condition, column)
			if numericComparisonOnStringKey(info, column, lower) || numericComparisonOnStringKey(info, column, upper) {
				return 0, false
			}
			hasConstantBound = hasConstantBound || lower != nil || upper != nil
		}
		if !hasConstantBound {
			continue
		}
		return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, column, info, index, sampleCache), true
	}
	return 0, false
}

func indexPrefixHasJoinColumn(index *db.VirtualIndex, prefix int, joinColumns map[string]bool) bool {
	if index == nil {
		return false
	}
	for i := 0; i < prefix && i < len(index.ColumnsL); i++ {
		if joinColumns[index.ColumnsL[i]] {
			return true
		}
	}
	return false
}

func residualEqualityColumnForTable(residual LogicalJoinResidual, tableID int) (string, bool) {
	if len(residual.TableIDs) != 1 || residual.TableIDs[0] != tableID {
		return "", false
	}
	expr := residual.Expr
	if p, ok := expr.(*parser.ParenthesesExpr); ok {
		expr = p.Expr
	}
	binary, ok := expr.(*parser.BinaryOperationExpr)
	if !ok || binary.Op != parser.OpEQ {
		return "", false
	}
	if column, ok := binary.L.(*parser.ColumnNameExpr); ok && extractValueFromExpr(binary.R) != nil {
		return strings.ToLower(column.Name.GetColumnNameL()), true
	}
	if column, ok := binary.R.(*parser.ColumnNameExpr); ok && extractValueFromExpr(binary.L) != nil {
		return strings.ToLower(column.Name.GetColumnNameL()), true
	}
	return "", false
}

func sortedStringKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func denseIntegerCardinalityBound(minValue, maxValue any, estimate, tableRows int64) (int64, bool) {
	minimum, minOK := integerCostValue(minValue)
	maximum, maxOK := integerCostValue(maxValue)
	if !minOK || !maxOK || maximum < minimum || estimate <= 0 {
		return 0, false
	}
	domain := maximum - minimum + 1
	if domain <= 0 || domain > tableRows {
		return 0, false
	}
	ratio := float64(domain) / float64(estimate)
	return domain, ratio >= 0.5 && ratio <= 1.5
}

func integerCostValue(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint:
		return int64(v), uint64(v) <= uint64(math.MaxInt64)
	case uint8:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint32:
		return int64(v), true
	case uint64:
		return int64(v), v <= uint64(math.MaxInt64)
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return parsed, err == nil
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func parameterizedJoinCostRows(outer, lookup *PlanNode, fallback int64) int64 {
	if outer == nil || lookup == nil || len(lookup.UsedIndexes) == 0 {
		return maxInt64(fallback, 1)
	}
	covered, _ := lookup.Details["local_predicates_covered"].(bool)
	if !covered {
		return maxInt64(fallback, 1)
	}
	return clampRows(float64(planCostRows(outer)) * float64(planCostRows(lookup)))
}

func buildNestedLoopPlan(outer, lookup *PlanNode, outputRows, costRows int64, predicates []LogicalJoinPredicate) *PlanNode {
	executions := math.Max(float64(planCostRows(outer)), 1)
	total := outer.TotalCost + executions*lookup.TotalCost
	startup := outer.StartupCost + lookup.StartupCost
	return &PlanNode{
		Operator:     PlanNestedLoopJoin,
		Children:     []*PlanNode{outer, lookup},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     maxInt64(costRows, 1),
		RowsExamined: clampRows(float64(outer.RowsExamined) + executions*float64(lookup.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, lookup.UsedIndexes),
		Properties:   PhysicalProperties{Ordering: append([]OrderKey(nil), outer.Properties.Ordering...)},
		Details:      map[string]any{"predicates": joinPredicateDetails(predicates)},
		Pipeline:     outer.Pipeline && lookup.Pipeline,
	}
}

func (b *InternalWhatIfBackend) buildBatchedKeyAccessPlan(outer, lookup *PlanNode, innerTable *LogicalTable,
	outputRows, costRows int64, predicates []LogicalJoinPredicate, options OptimizeOptions) *PlanNode {
	if options.DisableBKA || outer == nil || lookup == nil || innerTable == nil || planCostRows(outer) < options.BKAMinOuterRows ||
		!hasEquiJoinPredicate(predicates) {
		return nil
	}
	indexName, _ := lookup.Details["index_used"].(string)
	if indexName == "" {
		return nil
	}

	const (
		batchEntryBytes = int64(48) // join key, row association, and range descriptor
		mrrEntryBytes   = int64(16) // rowid plus range bookkeeping
	)
	batchRows := options.BKAJoinBufferBytes / batchEntryBytes
	if !options.DisableMRR {
		batchRows = minInt64(batchRows, options.MRRBufferBytes/mrrEntryBytes)
	}
	if batchRows < 2 {
		return nil
	}
	batchRows = minInt64(batchRows, planCostRows(outer))
	batchCount := int64(math.Ceil(float64(planCostRows(outer)) / float64(batchRows)))
	model := NewCostContext(b.DBCtx).Cost

	// Sorting the keys inside each batch improves B-tree leaf locality. MySQL's
	// exact handler cost is engine-specific, so keep this as an explicit,
	// conservative fraction of key comparison cost.
	sortComparisons := float64(planCostRows(outer)) * math.Log2(math.Max(float64(batchRows), 2))
	batchBuildCost := float64(planCostRows(outer))*model.RowEvaluateCost*0.25 + sortComparisons*model.KeyCompareCost*0.15
	indexTraversalCost := float64(planCostRows(outer)) * lookup.StartupCost * 0.65
	fetchedRows := clampRows(float64(planCostRows(outer)) * float64(planCostRows(lookup)))
	innerEvalCost := float64(fetchedRows) * (model.RowEvaluateCost + model.KeyCompareCost)

	innerCost := indexTraversalCost + innerEvalCost
	innerOperator := PlanOperator(PlanParameterizedLookup)
	mrrPages := int64(0)
	if !options.DisableMRR {
		rowsPerPage := float64(1)
		if info := b.tableInfoForLogical(innerTable); info != nil && info.GetRowsPerPage() > 0 {
			rowsPerPage = info.GetRowsPerPage()
		}
		rowsPerBatch := math.Max(float64(fetchedRows)/float64(batchCount), 1)
		clusterFactor := 0.75
		if info := b.tableInfoForLogical(innerTable); info != nil {
			if stats := indexStatsByName(info, indexName); stats != nil && stats.ClusterFactorValid {
				clusterFactor = stats.ClusterFactor
			}
		}
		// Ordered MRR approaches one visit per populated page for clustered data;
		// random secondary keys can require close to two page groups per batch.
		pagesPerBatch := math.Max(math.Ceil(rowsPerBatch/rowsPerPage*(1+clusterFactor)), 1)
		mrrPages = int64(math.Min(pagesPerBatch*float64(batchCount), float64(fetchedRows)))
		if info := b.tableInfoForLogical(innerTable); info != nil {
			innerCost += pageReadCost(NewCostContext(b.DBCtx), float64(mrrPages), info.GetDataLength(), info.GetBufferPoolSize())
		} else {
			innerCost += float64(mrrPages) * model.IOBlockReadCost
		}
		innerOperator = PlanMultiRangeRead
	} else {
		innerCost += float64(fetchedRows) * model.MemoryBlockReadCost
	}

	inner := &PlanNode{
		Operator:     innerOperator,
		StartupCost:  lookup.StartupCost,
		RunCost:      math.Max(innerCost-lookup.StartupCost, 0),
		TotalCost:    innerCost,
		OutputRows:   clampRows(float64(outer.OutputRows) * float64(lookup.OutputRows)),
		CostRows:     fetchedRows,
		RowsExamined: fetchedRows,
		Properties:   lookup.Properties,
		UsedIndexes:  append([]IndexRef(nil), lookup.UsedIndexes...),
		Details: boundAccessDetails(map[string]any{
			"database": innerTable.Relation.Database,
			"table":    innerTable.RealName, "alias": innerTable.Alias,
			"index_used": indexName, "batch_count": batchCount,
			"batch_rows": batchRows, "mrr_pages": mrrPages,
			"mrr_page_cost_source": "engine_cost+buffer_pool",
			"rows_per_lookup":      lookup.RowsExamined,
			"matched_prefix":       lookup.Details["matched_prefix"],
			"constant_keys":        lookup.Details["constant_keys"],
		}, innerTable.Node),
		Pipeline: true,
	}
	if basis, ok := lookup.Details["lookup_estimate_basis"]; ok {
		inner.Details["lookup_estimate_basis"] = basis
	}
	total := outer.TotalCost + batchBuildCost + inner.TotalCost
	ordinary := buildNestedLoopPlan(outer, lookup, outputRows, costRows, predicates)
	if total >= ordinary.TotalCost {
		return nil
	}
	firstBatchFraction := math.Min(float64(batchRows)/float64(planCostRows(outer)), 1)
	startup := outer.StartupCost + batchBuildCost*firstBatchFraction + lookup.StartupCost
	return &PlanNode{
		Operator:     PlanBatchedKeyAccess,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     maxInt64(costRows, 1),
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(fetchedRows)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, lookup.UsedIndexes),
		Details: map[string]any{
			"algorithm": "BKA", "mrr": !options.DisableMRR,
			"batch_count": batchCount, "batch_rows": batchRows,
			"join_buffer_bytes": options.BKAJoinBufferBytes,
			"mrr_buffer_bytes":  options.MRRBufferBytes,
			"predicates":        joinPredicateDetails(predicates),
		},
		Pipeline: outer.Pipeline,
	}
}

func indexStatsByName(info *db.TableInfo, name string) *db.IndexStats {
	if info == nil || name == "" {
		return nil
	}
	for _, index := range info.GetIndexStats() {
		if index != nil && strings.EqualFold(index.Name, name) {
			return index
		}
	}
	for _, index := range info.GetVirtualIndexes() {
		if index != nil && strings.EqualFold(index.Name, name) {
			return index.GetStatistics()
		}
	}
	return nil
}

func (b *InternalWhatIfBackend) buildHashJoinPlan(probe, build *PlanNode, outputRows, costRows int64,
	predicates []LogicalJoinPredicate) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	probeRows := maxInt64(planCostRows(probe), 1)
	buildRows := maxInt64(planCostRows(build), 1)
	rawRows := float64(probeRows) * float64(buildRows)
	classicOutputRows := clampRows(rawRows)
	if hasEquiJoinPredicate(predicates) {
		classicOutputRows = clampRows(rawRows * COND_FILTER_EQUALITY)
	}
	total := classicHashJoinTotalCost(model, probe.TotalCost, build.TotalCost, probeRows, buildRows,
		planAccessMethod(build) == string(AccessMethodIndexRangeScan))
	startup := build.TotalCost + probe.StartupCost
	return &PlanNode{
		Operator:     PlanHashJoin,
		Children:     []*PlanNode{probe, build},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     maxInt64(classicOutputRows, costRows),
		RowsExamined: clampRows(float64(probe.RowsExamined) + float64(build.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(probe.UsedIndexes, build.UsedIndexes),
		Details:      map[string]any{"predicates": joinPredicateDetails(predicates), "build_rows": build.OutputRows},
		Pipeline:     true,
	}
}

func classicHashJoinTotalCost(model *costModel, probeCost, buildCost float64, probeRows, buildRows int64, rangeScan bool) float64 {
	rawRows := float64(probeRows) * float64(buildRows)
	// The 8.0 classic optimizer prices a join-buffer/hash scan from the
	// pre-filter prefix rowcount. This is why EXPLAIN costs can be orders of
	// magnitude above an additive runtime hash-table model.
	joinBufferCost := rawRows * model.RowEvaluateCost
	buildAccessCost := buildCost
	if rangeScan {
		// The classic optimizer does not apply join-buffer reuse to a range
		// access path. calculate_scan_cost() multiplies the complete range
		// read by the preceding prefix rowcount, while row evaluation is added
		// separately by POSITION::set_prefix_join_cost (sql/sql_planner.cc).
		rangeReadCost := math.Max(buildCost-float64(buildRows)*model.RowEvaluateCost, 0)
		buildAccessCost = rangeReadCost * float64(probeRows)
	}
	return buildAccessCost + probeCost + joinBufferCost
}

func planAccessMethod(node *PlanNode) string {
	if node == nil {
		return ""
	}
	if accessMethod, _ := node.Details["access_method"].(string); accessMethod != "" {
		return accessMethod
	}
	if len(node.Children) == 1 {
		return planAccessMethod(node.Children[0])
	}
	return ""
}

func (b *InternalWhatIfBackend) applyJoinRootOperators(query *LogicalQuery, root *PlanNode,
	design *PhysicalDesign) *PlanNode {
	return b.applyJoinRootOperatorsWithOptions(query, root, design, DefaultGlobalOptimizeOptions())
}

func (b *InternalWhatIfBackend) applyJoinRootOperatorsWithOptions(query *LogicalQuery, root *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	if options.WholeQueryCost {
		grouped := query.Root.HasGroupBy()
		groupedRows := minInt64(root.OutputRows, clampRows(math.Sqrt(float64(root.OutputRows))*2))
		bound := int64(math.MaxInt64)
		if grouped {
			bound = b.joinGroupBound(query)
			groupedRows = min(groupedRows, bound)
		}
		root = b.applyWorkAggregation(query, root, grouped, groupedRows)
		if bound != math.MaxInt64 {
			root.Details["predicate_group_upper_bound"] = bound
		}
	} else if query.Root.HasGroupBy() {
		groupedRows := clampRows(math.Sqrt(float64(root.OutputRows)) * 2)
		root = wrapPlanNode(root, PlanGroup, 0, groupedRows, true)
	}
	if query.Root.Distinct {
		distinctRows := clampRows(math.Sqrt(float64(root.OutputRows)) * 2)
		if options.WholeQueryCost {
			distinctRows = minInt64(root.OutputRows, distinctRows)
		}
		root = wrapPlanNode(root, PlanDistinct, float64(planCostRows(root))*model.RowEvaluateCost, distinctRows, true)
		if options.WholeQueryCost {
			root.CostRows = distinctRows
		}
	}
	root = b.applyWindowOperatorsWithOptions(query, root, design, options)
	if options.WholeQueryCost && hasWhereSubqueries(query) && !query.Root.HasGroupBy() &&
		!query.Root.Distinct && len(query.Windows) == 0 && queryAggregateCount(query) == 0 {
		if stmt, ok := query.Statement.(*parser.SelectStmt); ok && stmt.OrderBy != nil && len(stmt.OrderBy.Items) > 0 {
			root, _ = orderedJoinPlan(query, root, design, options)
		}
		return root
	}
	ordered := false
	root, ordered = orderedJoinPlan(query, root, design, options)
	if query.Root.HasOrderBy() && !ordered {
		rowWidth := int64(estimatedSortRowSize80)
		if len(query.Tables) > 0 {
			var sumWidth int64
			for _, t := range query.Tables {
				sumWidth += sortRowSizeBytes(b.tableInfoForLogical(t))
			}
			if sumWidth > 0 {
				rowWidth = sumWidth
			}
		}
		sortRows := planCostRows(root)
		sortCost := estimateSortCostForOptions(NewCostContext(b.DBCtx), sortRows, rowWidth, options)
		if !options.WholeQueryCost {
			if limit := logicalQueryLimit(query.Statement); limit != nil {
				count, countOK := integerExprValue(limit.Count)
				offset, offsetOK := integerExprValue(limit.Offset)
				if countOK && offsetOK && count >= 0 && offset >= 0 && limitRequiredRows(count, offset) < sortRows {
					sortCost = 0
				}
			}
		}
		root = wrapPlanNode(root, PlanSort, sortCost, root.OutputRows, true)
	}
	limit := logicalQueryLimit(query.Statement)
	if limit == nil {
		return root
	}
	count, countOK := integerExprValue(limit.Count)
	offset, offsetOK := integerExprValue(limit.Offset)
	if !countOK || !offsetOK || count < 0 || offset < 0 {
		return root
	}
	if options.WholeQueryCost && queryCalculatesFoundRows(query) {
		return buildLimitPlanWithFullInput(root, count, offset)
	}
	if options.WholeQueryCost && count > 0 && ordered && root.Pipeline && query.Root.HasOrderBy() &&
		!query.Root.HasGroupBy() && !query.Root.Distinct && len(query.Windows) == 0 && queryAggregateCount(query) == 0 {
		return buildLimitPlanWithCostEarlyStop(root, count, offset)
	}
	return buildLimitPlan(root, count, offset)
}

func logicalQueryLimit(stmt parser.StmtNode) *parser.Limit {
	switch query := stmt.(type) {
	case *parser.SelectStmt:
		return query.Limit
	case *parser.SetOprStmt:
		return query.Limit
	default:
		return nil
	}
}

func connectingJoinPredicates(predicates []LogicalJoinPredicate, outerMask, innerTableID int) []LogicalJoinPredicate {
	result := make([]LogicalJoinPredicate, 0)
	for _, predicate := range predicates {
		if predicate.Left.TableID == innerTableID && outerMask&(1<<predicate.Right.TableID) != 0 {
			result = append(result, predicate)
		}
		if predicate.Right.TableID == innerTableID && outerMask&(1<<predicate.Left.TableID) != 0 {
			result = append(result, predicate)
		}
	}
	return result
}

func joinPredicateDetails(predicates []LogicalJoinPredicate) []string {
	result := make([]string, 0, len(predicates))
	for _, predicate := range predicates {
		result = append(result, joinPredicateDetail(predicate))
	}
	sort.Strings(result)
	return result
}

func joinResidualDetails(residuals []LogicalJoinResidual) []string {
	result := make([]string, 0, len(residuals))
	for _, residual := range residuals {
		if residual.Expr == nil {
			continue
		}
		result = append(result, exprDetail(residual.Expr))
	}
	sort.Strings(result)
	return result
}

func exprDetail(expr parser.ExprNode) string {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return exprDetail(e.Expr)
	case *parser.BinaryOperationExpr:
		return exprOperandDetail(e.L) + e.Op.Literal() + exprOperandDetail(e.R)
	default:
		var text strings.Builder
		expr.Format(&text)
		if text.Len() > 0 {
			return text.String()
		}
		return expr.Text()
	}
}

func exprOperandDetail(expr parser.ExprNode) string {
	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		table := firstNonEmptyCostString(e.Name.Table.L, e.Name.ResolvedTable.L, e.Name.ActualTable().L)
		column := firstNonEmptyCostString(e.Name.ResolvedName.L, e.Name.Name.L)
		if table != "" {
			return table + "." + column
		}
		return column
	case *parser.ValueExpr:
		return fmt.Sprintf("%v", e.GetValue())
	default:
		return exprDetail(expr)
	}
}

func joinPredicateDetail(predicate LogicalJoinPredicate) string {
	op := predicate.Op
	if op == 0 {
		op = parser.OpEQ
	}
	return fmt.Sprintf("%s.%s%s%s.%s", predicate.Left.Table, predicate.Left.Column, joinPredicateOperator(op), predicate.Right.Table, predicate.Right.Column)
}

func joinPredicateOperator(op parser.Op) string {
	switch op {
	case parser.OpNullEQ:
		return "<=>"
	case parser.OpNE:
		return "!="
	case parser.OpLT:
		return "<"
	case parser.OpLE:
		return "<="
	case parser.OpGT:
		return ">"
	case parser.OpGE:
		return ">="
	default:
		return "="
	}
}

func isEquiJoinPredicate(predicate LogicalJoinPredicate) bool {
	return predicate.Op == 0 || predicate.Op == parser.OpEQ || predicate.Op == parser.OpNullEQ
}

func hasEquiJoinPredicate(predicates []LogicalJoinPredicate) bool {
	for _, predicate := range predicates {
		if isEquiJoinPredicate(predicate) {
			return true
		}
	}
	return false
}

func nonEquiJoinSelectivity(op parser.Op) float64 {
	switch op {
	case parser.OpNE:
		return 0.9
	case parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
		return 0.33
	default:
		return 0.5
	}
}

func mergeIndexRefs(groups ...[]IndexRef) []IndexRef {
	seen := make(map[string]bool)
	var result []IndexRef
	for _, group := range groups {
		for _, index := range group {
			relationKey := index.Relation
			if relationKey.Table == "" {
				relationKey.Table = strings.ToLower(index.Table)
			}
			key := relationKey.Encode() + "|" + strings.ToLower(index.Name)
			if seen[key] {
				continue
			}
			seen[key] = true
			result = append(result, index)
		}
	}
	return result
}

func cheaperJoinEntry(current, candidate *joinMemoEntry) *joinMemoEntry {
	if candidate == nil || candidate.plan == nil {
		return current
	}
	if current == nil || current.plan == nil || candidate.plan.TotalCost < current.plan.TotalCost {
		return candidate
	}
	return current
}

func bitsSet(value int) int {
	count := 0
	for value > 0 {
		count += value & 1
		value >>= 1
	}
	return count
}

func clampRows(rows float64) int64 {
	if math.IsNaN(rows) || rows <= 1 {
		return 1
	}
	if math.IsInf(rows, 1) || rows >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Ceil(rows))
}

func minFloat(values ...float64) float64 {
	result := float64(1)
	for _, value := range values {
		if value < result {
			result = value
		}
	}
	return result
}

func uniqueCostStrings(values []string) []string {
	seen := make(map[string]bool)
	var result []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}
