package cost

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

type OptimizeOptions struct {
	// WholeQueryCost includes producer and blocking-operator work omitted by
	// MySQL's displayed query-block cost. It is not Last_query_cost calibration.
	WholeQueryCost              bool
	RecursiveCTEMaxIterations   int
	RecursiveCTEMemoryBytes     int64
	RecursiveCTEDefaultRowWidth int64
	BKAJoinBufferBytes          int64
	MRRBufferBytes              int64
	BKAMinOuterRows             int64
	DisableBKA                  bool
	DisableMRR                  bool
	PlanConstraints             *PlanConstraints
}

func DefaultGlobalOptimizeOptions() OptimizeOptions {
	return OptimizeOptions{
		RecursiveCTEMaxIterations:   1000,
		RecursiveCTEMemoryBytes:     16 * 1024 * 1024,
		RecursiveCTEDefaultRowWidth: 100,
		BKAJoinBufferBytes:          256 * 1024,
		MRRBufferBytes:              256 * 1024,
		BKAMinOuterRows:             8,
	}
}

type WhatIfBackend interface {
	Name() string
	Optimize(context.Context, *LogicalQuery, *PhysicalDesign, OptimizeOptions) (*QueryPlanEstimate, error)
}

type InternalWhatIfBackend struct {
	DBCtx            *db.DBContext
	TableInfos       map[relation.Key]*db.TableInfo
	planCache        *optimizationPlanCache
	accessCache      *joinAccessPathCache
	cardinalityCache *joinCardinalityCache
}

func NewInternalWhatIfBackend(dbCtx *db.DBContext, tableInfos map[relation.Key]*db.TableInfo) *InternalWhatIfBackend {
	return NewInternalWhatIfBackendWithCache(dbCtx, tableInfos, nil)
}

func NewInternalWhatIfBackendWithCache(dbCtx *db.DBContext, tableInfos map[relation.Key]*db.TableInfo,
	shared *SharedOptimizationCache) *InternalWhatIfBackend {
	return &InternalWhatIfBackend{
		DBCtx: dbCtx, TableInfos: tableInfos,
		planCache:        newOptimizationPlanCacheWithShared(shared),
		accessCache:      newJoinAccessPathCache(),
		cardinalityCache: newJoinCardinalityCache(),
	}
}

func (b *InternalWhatIfBackend) Name() string { return "INTERNAL_MODEL" }

// Optimize builds the cheapest internal physical plan for a logical query under
// the supplied physical design. The returned costs are comparable only within
// this internal model; they are not MySQL optimizer costs or execution time.
func (b *InternalWhatIfBackend) Optimize(ctx context.Context, query *LogicalQuery, design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if query == nil {
		return nil, fmt.Errorf("logical query is empty")
	}

	if options.WholeQueryCost {
		if reason := unsupportedWholeQueryWork(query); reason != "" {
			return &QueryPlanEstimate{Valid: false, UnsupportedScope: true, Unsupported: []string{reason}}, nil
		}
	}
	options = b.applyOptimizerSwitches(options)
	options = normalizeOptimizeOptions(options)
	if err := validatePlanConstraints(query.Root, design, options.PlanConstraints); err != nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{err.Error()}}, nil
	}

	// The cache key includes the logical query, visible indexes, table statistics,
	// cost model, and planner options, so cached plans remain valid for what-if
	// comparisons while avoiding repeated optimization during candidate search.
	cacheKey := b.optimizationCacheKey(query, design, options)
	if cached, ok := b.planCache.get(cacheKey); ok {
		return cached, nil
	}
	var estimate *QueryPlanEstimate
	var singleTablePaths []*AccessPathEstimate
	var err error

	// Dispatch by semantic query shape. Each specialized optimizer owns the SQL
	// rules that are unique to that shape instead of forcing all plans through a
	// single table-centric path.
	switch {
	case query.DML != nil:
		estimate, err = b.optimizeDML(ctx, query, design, options)
	case query.SetOp != nil:
		estimate, err = b.optimizeSetOperation(ctx, query, design, options)
	case query.JoinTree != nil || query.OuterJoin != nil:
		estimate, err = b.optimizeOuterJoin(ctx, query, design, options)
	case query.CTE != nil:
		if query.CTE.Recursive != nil {
			estimate, err = b.optimizeRecursiveCTE(ctx, query, design, options)
		} else {
			estimate, err = b.optimizeSimpleCTE(ctx, query, design, options)
		}
	case len(query.Tables) > 1:
		estimate, err = b.optimizeInnerJoin(ctx, query, design, options)
	case len(query.Tables) == 1 && query.Tables[0].SourceQuery != nil && query.Tables[0].DerivedName != "":
		estimate, err = b.optimizeSingleDerived(ctx, query, design, options)
	case query.ConstantRows > 0:
		estimate, err = b.optimizeConstantQuery(query, design, options)
	default:
		estimate, singleTablePaths, err = b.optimizeSingleTable(ctx, query, design, options)
	}
	if err != nil {
		return estimate, err
	}
	// Subqueries are attached after the outer query block has a valid root plan,
	// because correlated strategies need the outer cardinality and cost rows.
	if estimate != nil && estimate.Valid && len(query.Subqueries) > 0 {
		estimate, err = b.attachSubqueryPlans(ctx, query, design, estimate, options)
		if err != nil {
			return estimate, err
		}
		if options.WholeQueryCost && len(singleTablePaths) != 0 {
			b.compareParameterizedExistence(query, design, options, singleTablePaths, estimate)
		}
	}
	if options.WholeQueryCost && estimate != nil && estimate.Valid && (query.SetOp != nil || queryAggregateCount(query) > 0 || (len(query.Tables) == 1 && query.Tables[0].DerivedName != "")) {
		estimate.Warnings = uniqueCostStrings(append(estimate.Warnings,
			"whole-query work uses existing operator coefficients; added materialization, deduplication and aggregation work is not calibrated to wall time",
			"selectivity uses available marginal statistics; uniformity, predicate independence, range and overlap fallbacks do not represent observed joint statistics"))
		estimate.Confidence = math.Min(estimate.Confidence, 0.65)
	}
	// Store a defensive copy through the plan cache implementation; callers also
	// receive clones on cache hits so later plan decoration cannot mutate entries.
	b.planCache.put(cacheKey, estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) applyOptimizerSwitches(options OptimizeOptions) OptimizeOptions {
	for _, info := range b.TableInfos {
		if info == nil || info.GetStats() == nil || info.GetStats().OptimizerSwitches == nil {
			continue
		}
		switches := info.GetStats().OptimizerSwitches
		// Server variables are read with the table statistics so every analysis
		// uses the same session-level BKA/MRR memory budgets as native MySQL.
		if info.GetStats().JoinBufferSize > 0 {
			options.BKAJoinBufferBytes = info.GetStats().JoinBufferSize
		}
		if info.GetStats().ReadRndBufferSize > 0 {
			options.MRRBufferBytes = info.GetStats().ReadRndBufferSize
		}
		if !switches.BatchedKeyAccess {
			options.DisableBKA = true
		}
		if !switches.MRR {
			options.DisableMRR = true
		}
		break
	}
	return options
}

func normalizeOptimizeOptions(options OptimizeOptions) OptimizeOptions {
	defaults := DefaultGlobalOptimizeOptions()
	if options.RecursiveCTEMaxIterations <= 0 {
		options.RecursiveCTEMaxIterations = defaults.RecursiveCTEMaxIterations
	}
	if options.RecursiveCTEMemoryBytes <= 0 {
		options.RecursiveCTEMemoryBytes = defaults.RecursiveCTEMemoryBytes
	}
	if options.RecursiveCTEDefaultRowWidth <= 0 {
		options.RecursiveCTEDefaultRowWidth = defaults.RecursiveCTEDefaultRowWidth
	}
	if options.BKAJoinBufferBytes <= 0 {
		options.BKAJoinBufferBytes = defaults.BKAJoinBufferBytes
	}
	if options.MRRBufferBytes <= 0 {
		options.MRRBufferBytes = defaults.MRRBufferBytes
	}
	if options.BKAMinOuterRows <= 0 {
		options.BKAMinOuterRows = defaults.BKAMinOuterRows
	}
	return options
}

func (b *InternalWhatIfBackend) optimizeConstantQuery(query *LogicalQuery, design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	rows := query.ConstantRows
	if rows <= 0 {
		rows = 1
	}
	model := NewCostContext(b.DBCtx).Cost
	total := float64(rows) * model.RowEvaluateCost
	root := &PlanNode{
		Operator: PlanValues, RunCost: total, TotalCost: total,
		OutputRows: rows, Details: map[string]any{"rows": rows}, Pipeline: true,
	}
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: 0.95}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) optimizeSingleDerived(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || len(query.Tables) != 1 || query.Tables[0].SourceQuery == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"derived relation is unavailable"}}, nil
	}
	entry, err := b.estimateDerivedRelation(ctx, query.Tables[0], design, options)
	if err != nil {
		return nil, err
	}
	if entry == nil || entry.plan == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"derived relation could not be optimized"}}, nil
	}
	root := entry.plan
	if query.Root != nil && query.Root.GetWhereExpr() != nil {
		selectivity := estimateExprTreeSelectivity(query.Root.GetWhereExpr(), nil)
		outputRows := clampRows(float64(root.OutputRows) * selectivity)
		costRows := clampRows(float64(planCostRows(root)) * selectivity)
		filterCost := 0.0
		if options.WholeQueryCost {
			filterCost = float64(root.OutputRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
			if root.OutputRows == 0 {
				outputRows, costRows = 0, 0
			}
		}
		root = &PlanNode{
			Operator:     PlanFilter,
			Children:     []*PlanNode{root},
			StartupCost:  root.StartupCost,
			RunCost:      root.RunCost + filterCost,
			TotalCost:    root.TotalCost + filterCost,
			OutputRows:   outputRows,
			CostRows:     costRows,
			RowsExamined: root.RowsExamined,
			Properties:   root.Properties,
			UsedIndexes:  append([]IndexRef(nil), root.UsedIndexes...),
			Details:      map[string]any{"selectivity": selectivity, "derived_filter": true},
			Pipeline:     root.Pipeline,
		}
	}
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{
		Valid: true, Root: root, Confidence: entry.confidence,
		Warnings: uniqueCostStrings(entry.warnings),
	}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) optimizeSingleTable(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, []*AccessPathEstimate, error) {
	if query == nil || query.Table == nil {
		return nil, nil, fmt.Errorf("logical query is empty")
	}
	info := b.tableInfoForVirtual(query.Table)
	if info == nil || !info.HasStats() || info.GetTableRows() <= 0 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"table statistics are unavailable"}}, nil, nil
	}
	originalInfo := info
	scopedInfo, pruning, err := scopeTableInfoForPartitions(query.Table, info)
	if err != nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{err.Error()}}, nil, nil
	}
	info = scopedInfo
	tableInfos := tableInfoMapWithScopedTable(b.TableInfos, physicalRelationKey(query.Table), originalInfo, info)

	resolved, err := resolveScenarioIndexes(design, query.Table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{err.Error()}}, nil, nil
	}
	paths := EnumerateAccessPaths(b.DBCtx, resolved.Indexes, query.Table,
		TableInfoMap{TableInfos: tableInfos}, &AccessPathOptions{RequireIndex: resolved.Force, WholeQueryCost: options.WholeQueryCost})
	if len(paths) == 0 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"cost model could not enumerate an access path"}}, nil, nil
	}
	// MySQL classic chooses the table access path before charging window and
	// other root query-block operators. In sql_planner.cc the candidate's base
	// cost is compared first; Window::compute_cost() is added only after that
	// candidate has been chosen. Comparing fully wrapped plans here can therefore
	// incorrectly reject the same ref/range path that MySQL uses merely because
	// its larger prefix row count produces a larger displayed window cost.
	paths = singleTableAccessPathsWithConstraints(paths, query, info, design, options)
	var orderings map[*AccessPathEstimate][]OrderKey
	if workOrderedQuery(query, options) && len(pruning.Selected) <= 1 {
		orderings = make(map[*AccessPathEstimate][]OrderKey)
		for _, path := range paths {
			ordering, support := singleTableOrder(path, query.Table, info, design, options.PlanConstraints)
			if support == orderUnknown {
				return &QueryPlanEstimate{Valid: false, UnsupportedScope: true,
					Unsupported: []string{"whole-query ORDER BY comparison requires existing index key directions or prefix lengths"}}, nil, nil
			}
			if support == orderSupported {
				orderings[path] = ordering
			}
		}
	}
	var selectedPath *AccessPathEstimate
	var root *PlanNode
	if options.WholeQueryCost && query.Table.HasGroupBy() {
		if groupedWork := newGroupedAccessWork(query, info, options, NewCostContext(b.DBCtx).Cost); groupedWork != nil {
			selectedPath, root = groupedWork.selectPlan(query, paths)
		}
	}
	if root == nil {
		selectedPath = selectClassicSingleTableAccessPath(paths)
		root = b.buildSingleTablePlan(query, design, selectedPath, info, pruning, options, orderings[selectedPath])
	}
	if root == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"cost model could not build a complete table plan"}}, nil, nil
	}
	if len(orderings) > 0 {
		// The cheapest complete scan can lose to an index that produces the
		// requested order, with or without LIMIT. Retain the leaf winner on
		// ties and compare only complete plans in the work model.
		for _, path := range paths {
			if path == selectedPath || len(orderings[path]) == 0 {
				continue
			}
			candidate := b.buildSingleTablePlan(query, design, path, info, pruning, options, orderings[path])
			if candidate != nil && candidate.TotalCost < root.TotalCost {
				root = candidate
				selectedPath = path
			}
		}
	}

	confidence := 0.65
	warnings := []string{"cardinality confidence is based on table statistics and heuristic predicate estimates"}
	if info.HasPageSamples() || len(info.GetHistogram()) > 0 {
		confidence = 0.8
		warnings = nil
	}
	if pruning.Warning != "" {
		warnings = append(warnings, pruning.Warning)
		confidence = math.Min(confidence, 0.75)
	}
	if selectedPath != nil && len(selectedPath.Warnings) > 0 {
		warnings = append(warnings, selectedPath.Warnings...)
		confidence = math.Min(confidence, 0.5)
	}
	warnings = append(warnings, resolved.Warnings...)
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: confidence, Warnings: warnings}
	finalizePlanEstimate(estimate)
	return estimate, paths, nil
}

func selectClassicSingleTableAccessPath(paths []*AccessPathEstimate) *AccessPathEstimate {
	return BestAccessPath(paths)
}

func singleTableAccessPathsWithConstraints(paths []*AccessPathEstimate, query *LogicalQuery,
	info *db.TableInfo, design *PhysicalDesign, options OptimizeOptions) []*AccessPathEstimate {
	table, constraints := query.Table, options.PlanConstraints
	candidates := paths
	forceScopes := []struct {
		scope  IndexUseScope
		items  *explain.VirtualFieldSet
		active bool
	}{
		{scope: IndexScopeGroupBy, items: table.GroupFields, active: table != nil && table.HasGroupBy()},
		{scope: IndexScopeOrderBy, items: table.OrderFields, active: table != nil && table.HasOrderBy()},
	}
	for _, forceScope := range forceScopes {
		if !forceScope.active {
			continue
		}
		resolved, err := resolveScenarioIndexes(design, table, forceScope.scope, constraints)
		if err != nil || !resolved.Force {
			continue
		}
		var forced []*AccessPathEstimate
		for _, path := range candidates {
			if forceScope.scope == IndexScopeOrderBy && workOrderedQuery(query, options) {
				if _, support := singleTableOrder(path, table, info, design, constraints); support != orderUnsupported {
					forced = append(forced, path)
				}
				continue
			}
			if accessPathSupportsOrderGroup(path, table, forceScope.items, info,
				design, constraints, forceScope.scope) {
				forced = append(forced, path)
			}
		}
		if len(forced) > 0 {
			candidates = forced
		}
	}
	return candidates
}

// Only simple ordered SELECTs can use the access path's post-filter
// cardinality directly. Subquery filters and blocking query-block operators
// need their own ordering and work estimates before LIMIT can stop them.
func workOrderedQuery(query *LogicalQuery, options OptimizeOptions) bool {
	return options.WholeQueryCost && query.Table.HasOrderBy() && !query.Table.HasGroupBy() &&
		!query.Table.Distinct && len(query.Windows) == 0 && len(query.Subqueries) == 0 &&
		queryAggregateCount(query) == 0
}

func (b *InternalWhatIfBackend) buildSingleTablePlan(query *LogicalQuery, design *PhysicalDesign,
	path *AccessPathEstimate, info *db.TableInfo, pruning partitionPruningResult, options OptimizeOptions,
	ordering []OrderKey) *PlanNode {
	if query == nil || query.Table == nil || path == nil || info == nil {
		return nil
	}
	var count, offset int64
	hasLimit := false
	if limit := logicalQueryLimit(query.Statement); limit != nil {
		var countOK, offsetOK bool
		count, countOK = integerExprValue(limit.Count)
		offset, offsetOK = integerExprValue(limit.Offset)
		hasLimit = countOK && offsetOK && count >= 0 && offset >= 0
	}
	workOrdered := workOrderedQuery(query, options)
	orderOrdered := len(ordering) > 0
	if !workOrdered {
		orderOrdered = accessPathSupportsOrderGroup(path, query.Table, query.Table.OrderFields, info,
			design, options.PlanConstraints, IndexScopeOrderBy)
	}
	root := path.PlanNode(physicalRelationKey(query.Table), query.Table.GetRealNameL(), query.Table.GetNameL())
	boundAccessDetails(root.Details, query.Table)
	addPartitionDetails(root.Details, pruning)
	if workOrdered {
		root.Properties.Ordering = ordering
	}
	groupOrdered := accessPathSupportsOrderGroup(path, query.Table, query.Table.GroupFields, info,
		design, options.PlanConstraints, IndexScopeGroupBy)
	hasGroup := query.Table.HasGroupBy()
	if options.WholeQueryCost {
		groupedRows := estimateGroupedRows(query.Table, info, root.OutputRows)
		root = b.applyWorkAggregation(query, root, hasGroup, minInt64(root.OutputRows, groupedRows))
	} else if hasGroup {
		groupedRows := estimateGroupedRows(query.Table, info, root.OutputRows)
		if groupedRows < 1 {
			groupedRows = 1
		}
		// Group is represented as a blocking operator. Access-path enumeration is
		// responsible only for leaf cost; any required ordering is charged below.
		root = wrapPlanNode(root, PlanGroup, 0, groupedRows, true)
	}
	if query.Table.Distinct {
		distinctRows := int64(math.Max(1, math.Min(float64(root.OutputRows), math.Sqrt(float64(root.OutputRows))*2)))
		if options.WholeQueryCost {
			distinctRows = minInt64(root.OutputRows, distinctRows)
		}
		distinctCost := float64(root.OutputRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
		root = wrapPlanNode(root, PlanDistinct, distinctCost, distinctRows, true)
		if options.WholeQueryCost {
			root.CostRows = distinctRows
		}
	}
	root = b.applyWindowOperatorsWithOptions(query, root, design, options)

	needsSort := hasGroup && !groupOrdered
	if query.Table.HasOrderBy() {
		if hasGroup {
			// A shared GROUP/ORDER key can reuse the same ordering. Different keys
			// require an explicit post-group sort regardless of the leaf ordering.
			needsSort = needsSort || !query.Table.OrderGroupSameColumns()
		} else {
			needsSort = !orderOrdered
		}
	}
	if needsSort {
		costCtx := NewCostContext(b.DBCtx)
		sortBufferRows := calcSortBufferRows(getSortBufferSize(b.DBCtx), int64(info.GetRowsPerPage()))
		sortRows := planCostRows(root)
		sortCost := estimateSortCost80(costCtx, sortRows, sortBufferRows)
		if !options.WholeQueryCost && hasLimit && offset < sortRows && count < sortRows-offset {
			sortCost = 0 // Preserve the legacy display-cost convention.
		}
		root = wrapPlanNode(root, PlanSort, sortCost, root.OutputRows, true)
	}

	if hasLimit {
		if options.WholeQueryCost && queryCalculatesFoundRows(query) {
			return buildLimitPlanWithFullInput(root, count, offset)
		}
		if workOrdered && count > 0 && orderOrdered && root.Pipeline {
			return buildLimitPlanWithCostEarlyStop(root, count, offset)
		}
		return buildLimitPlan(root, count, offset)
	}
	return root
}

func buildLimitPlan(root *PlanNode, count, offset int64) *PlanNode {
	return buildLimitPlanWithCostPolicy(root, count, offset, false, true)
}

func buildLimitPlanWithCostEarlyStop(root *PlanNode, count, offset int64) *PlanNode {
	return buildLimitPlanWithCostPolicy(root, count, offset, true, true)
}

func queryCalculatesFoundRows(query *LogicalQuery) bool {
	stmt, ok := query.Statement.(*parser.SelectStmt)
	return ok && stmt.SelectStmtOpts != nil && stmt.CalcFoundRows
}

func buildLimitPlanWithFullInput(root *PlanNode, count, offset int64) *PlanNode {
	limited := buildLimitPlanWithCostPolicy(root, count, offset, false, false)
	if limited != root {
		limited.Details["calc_found_rows"] = true
		// Rows may be emitted incrementally, but an upper consumer cannot
		// cancel the remaining work required to calculate the full count.
		limited.Pipeline = false
	}
	return limited
}

func limitRequiredRows(count, offset int64) int64 {
	if count > math.MaxInt64-offset {
		return math.MaxInt64
	}
	return offset + count
}

func buildLimitPlanWithCostPolicy(root *PlanNode, count, offset int64, reduceTotalCost, allowEarlyStop bool) *PlanNode {
	if root == nil || count < 0 || offset < 0 {
		return root
	}
	required := limitRequiredRows(count, offset)
	outputRows := int64(0)
	if offset < root.OutputRows {
		outputRows = minInt64(count, root.OutputRows-offset)
	}
	costRows := planCostRows(root)
	adjustAccess := reduceTotalCost && (root.Operator == PlanIndexScan || root.Operator == PlanParameterizedLookup) &&
		len(root.Children) == 0
	costOutputRows := int64(0)
	if offset < costRows {
		costOutputRows = minInt64(count, costRows-offset)
	}
	total := root.TotalCost
	rowsExamined := root.RowsExamined
	// If the estimated output exceeds the available input, it cannot be
	// used as a residual pass rate. Keep the full work estimate in that case.
	if allowEarlyStop && root.Pipeline && costRows > 0 && required < costRows && (!adjustAccess || costRows <= root.RowsExamined) {
		if reduceTotalCost {
			total = root.CostForRows(required)
		}
		if required <= 0 {
			rowsExamined = 0
		} else if root.RowsExamined > 0 {
			rowsExamined = minInt64(root.RowsExamined, clampRows(float64(root.RowsExamined)*float64(required)/float64(costRows)))
		}
		if adjustAccess {
			// Report the consumed prefix on the access itself as well as on
			// LIMIT. Work-mode CostRows counts rows that pass residual filters.
			prefix := *root
			prefix.TotalCost, prefix.RunCost = total, math.Max(total-root.StartupCost, 0)
			prefix.RowsExamined, prefix.CostRows = rowsExamined, required
			prefix.OutputRows = minInt64(root.OutputRows, required)
			root = &prefix
		}
	}
	startup := root.StartupCost
	if reduceTotalCost {
		startup = math.Min(startup, total)
	}
	return &PlanNode{
		Operator:     PlanLimit,
		Children:     []*PlanNode{root},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     costOutputRows,
		RowsExamined: rowsExamined,
		Properties:   root.Properties,
		UsedIndexes:  append([]IndexRef(nil), root.UsedIndexes...),
		Details:      map[string]any{"count": count, "offset": offset},
		Pipeline:     root.Pipeline,
	}
}

func accessPathSupportsOrderGroup(path *AccessPathEstimate, table *explain.VirtualTable,
	items *explain.VirtualFieldSet, info *db.TableInfo, design *PhysicalDesign,
	constraints *PlanConstraints, scope IndexUseScope) bool {
	if path == nil || table == nil || items == nil || items.Len() == 0 || len(path.UsedIndexes) != 1 {
		return false
	}
	usedName := path.UsedIndexes[0].Name
	if !indexAllowedForScope(design, table, scope, constraints, usedName) {
		return false
	}
	indexes := make([]*db.VirtualIndex, 0, 1)
	for _, index := range path.indexes {
		if index != nil && strings.EqualFold(index.Name, usedName) {
			indexes = append(indexes, index)
		}
	}
	if len(indexes) == 0 {
		return false
	}
	return len(indexCanOptimizeOrderGroup(indexes, table, items,
		TableInfoMap{TableInfos: map[relation.Key]*db.TableInfo{physicalRelationKey(table): info}})) > 0
}

func wrapPlanNode(child *PlanNode, operator PlanOperator, operatorCost float64, outputRows int64, blocking bool) *PlanNode {
	total := child.TotalCost + math.Max(operatorCost, 0)
	startup := child.StartupCost
	pipeline := !blocking && child.Pipeline
	if blocking {
		startup = total
	}
	return &PlanNode{
		Operator:     operator,
		Children:     []*PlanNode{child},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     planCostRows(child),
		RowsExamined: child.RowsExamined,
		UsedIndexes:  append([]IndexRef(nil), child.UsedIndexes...),
		Pipeline:     pipeline,
	}
}

func estimateVirtualTableOutputRows(table interface {
	GetWhereExpr() parser.ExprNode
	GetWhereDNF() *explain.DNFResult
}, info *db.TableInfo) int64 {
	if table == nil || info == nil {
		return 0
	}
	rows := info.GetTableRows()
	if rows <= 0 {
		return 0
	}
	selectivity := estimateExprTreeSelectivity(table.GetWhereExpr(), info)
	if table.GetWhereExpr() == nil && table.GetWhereDNF() != nil {
		selectivity = estimateDNFLogicalSelectivity(table.GetWhereDNF(), info)
	}
	return minInt64(rows, int64(math.Max(float64(rows)*clampSelectivity(selectivity), 1)))
}

func estimateDNFLogicalSelectivity(dnf *explain.DNFResult, info *db.TableInfo) float64 {
	if dnf == nil || len(dnf.Conjuncts) == 0 {
		return 1
	}
	combined := float64(0)
	for _, conjunct := range dnf.Conjuncts {
		if conjunct == nil {
			continue
		}
		andSelectivity := float64(1)
		seen := make(map[parser.ExprNode]bool)
		for _, condition := range conjunct.OpConditions.Data() {
			if condition == nil {
				continue
			}
			conditionSelectivity := float64(0.1)
			if condition.Expr != nil {
				// BETWEEN contributes two access bounds backed by one predicate.
				if seen[condition.Expr] {
					continue
				}
				seen[condition.Expr] = true
				conditionSelectivity = estimateExprTreeSelectivity(condition.Expr, info)
			} else {
				switch condition.Code {
				case explain.OpConditionCodeEq:
					if column := info.GetColumnStats(condition.ColumnL); column != nil && column.DistinctCount > 0 {
						conditionSelectivity = 1 / float64(column.DistinctCount)
					}
				case explain.OpConditionCodeRange:
					conditionSelectivity = COND_FILTER_INEQUALITY
				case explain.OpConditionCodeIn:
					conditionSelectivity = IN_MAX_FILTER
				case explain.OpConditionCodeLike, explain.OpConditionCodeLikeWild:
					conditionSelectivity = 0.25
				}
			}
			andSelectivity *= clampSelectivity(conditionSelectivity)
		}
		for _, condition := range conjunct.OtherConditions.Data() {
			if seen[condition] {
				continue
			}
			seen[condition] = true
			andSelectivity *= clampSelectivity(estimateExprTreeSelectivity(condition, info))
		}
		combined = combined + andSelectivity - combined*andSelectivity
	}
	return clampSelectivity(combined)
}

func clampSelectivity(selectivity float64) float64 {
	if selectivity <= 0 {
		return 0.000001
	}
	if selectivity > 1 {
		return 1
	}
	return selectivity
}

func integerExprValue(expr parser.ExprNode) (int64, bool) {
	if expr == nil {
		return 0, true
	}
	value := parser.ExtractValueFromExpr(expr)
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case uint64:
		if v > math.MaxInt64 {
			return 0, false
		}
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
