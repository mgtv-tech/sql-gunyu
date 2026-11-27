package cost

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type OptimizeOptions struct {
	hasWhereExists bool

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
	MaxExistenceProbeDepth      int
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

type immutableSnapshotCache struct {
	mu          sync.RWMutex
	fullFP      string
	fullFPSet   bool
	singleTable map[relation.Key]string
}

type InternalWhatIfBackend struct {
	DBCtx            *db.DBContext
	TableInfos       map[relation.Key]*db.TableInfo
	planCache        *optimizationPlanCache
	accessCache      *joinAccessPathCache
	cardinalityCache *joinCardinalityCache
	sampleCache      *db.SampleMatchCache
	// Set only on the stack-local backend for one Optimize call and its
	// subqueries. An independent call must revalidate a mutable caller map.
	probeSnapshot      string
	sampleScope        string
	immutableSnapshots bool
	snapshotMemo       *immutableSnapshotCache
}

// FreezeSnapshotIdentity opts this backend into search-scoped memoization of
// full-map and per-table statistics fingerprints. Callers must only invoke
// FreezeSnapshotIdentity when the backend's TableInfos map and every TableInfo
// entry inside it remain immutable for the lifetime of the backend.
func (b *InternalWhatIfBackend) FreezeSnapshotIdentity() {
	if b == nil {
		return
	}
	b.immutableSnapshots = true
	if b.snapshotMemo == nil {
		b.snapshotMemo = &immutableSnapshotCache{
			singleTable: make(map[relation.Key]string),
		}
	}
}

func NewInternalWhatIfBackend(dbCtx *db.DBContext, tableInfos map[relation.Key]*db.TableInfo) *InternalWhatIfBackend {
	return NewInternalWhatIfBackendWithCache(dbCtx, tableInfos, nil)
}

func NewInternalWhatIfBackendWithCache(dbCtx *db.DBContext, tableInfos map[relation.Key]*db.TableInfo,
	shared *SharedOptimizationCache) *InternalWhatIfBackend {
	var sampleCache *db.SampleMatchCache
	if dbCtx != nil {
		sampleCache = dbCtx.SampleMatchCache()
	} else {
		sampleCache = db.NewSampleMatchCache(db.DefaultSampleMatchCacheMaxEntries)
	}
	return &InternalWhatIfBackend{
		DBCtx: dbCtx, TableInfos: tableInfos,
		planCache:        newOptimizationPlanCacheWithShared(shared),
		accessCache:      newJoinAccessPathCache(),
		cardinalityCache: newJoinCardinalityCache(),
		sampleCache:      sampleCache,
	}
}

// SampleMatchCache returns the request-scoped sample match cache used by this
// backend across baseline and candidate evaluations.
func (b *InternalWhatIfBackend) SampleMatchCache() *db.SampleMatchCache {
	if b == nil {
		return nil
	}
	if b.sampleCache != nil {
		return b.sampleCache
	}
	if b.DBCtx != nil {
		return b.DBCtx.SampleMatchCache()
	}
	return nil
}

// SetSampleMatchCache overrides the request-scoped sample match cache used by
// this backend.
func (b *InternalWhatIfBackend) SetSampleMatchCache(cache *db.SampleMatchCache) {
	if b == nil {
		return
	}
	b.sampleCache = cache
}

func (b *InternalWhatIfBackend) newCostContext() *CostContext {
	costCtx := NewCostContext(b.DBCtx)
	if sc := b.SampleMatchCache(); sc != nil {
		costCtx.sampleCache = sc
	}
	return costCtx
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
		reason, normalizeMembership, hasWhereExists := wholeQueryWorkScope(query)
		options.hasWhereExists = hasWhereExists
		if reason == "" && normalizeMembership {
			query, reason = prepareExistsLimits(query)
		}
		if reason != "" {
			return &QueryPlanEstimate{UnsupportedScope: true, Unsupported: []string{reason}}, nil
		}
	}
	options = b.applyOptimizerSwitches(options)
	options = normalizeOptimizeOptions(options)
	if err := validatePlanConstraints(query.Root, design, options.PlanConstraints); err != nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{err.Error()}}, nil
	}

	if query.emptyExistsFilter {
		empty := &PlanNode{Operator: PlanValues, Details: map[string]any{"rows": int64(0)}, Pipeline: true}
		root := b.applyJoinRootOperatorsWithOptions(query, empty, design, options)
		estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: 1}
		finalizePlanEstimate(estimate)
		return estimate, nil
	}

	// The cache key includes the logical query, visible indexes, table statistics,
	// cost model, and planner options, so cached plans remain valid for what-if
	// comparisons while avoiding repeated optimization during candidate search.
	// For unregistered mutable TableInfo inputs (sampleRevision == 0 or not
	// registered in DBCtx.analysisSnapshots), scope SampleMatchCache by the
	// current stats content fingerprint so in-place caller mutations between
	// Optimize calls never reuse stale match counts.
	if b.sampleScope == "" && !b.DBCtx.AllRegisteredAnalysisSnapshots(b.TableInfos) {
		local := *b
		statsScope := b.planningSnapshot(options.WholeQueryCost)
		local.sampleScope = statsScope
		if baseCache := b.SampleMatchCache(); baseCache != nil {
			local.sampleCache = baseCache.WithScope(statsScope)
		}
		if options.WholeQueryCost && local.probeSnapshot == "" {
			local.probeSnapshot = statsScope
		}
		b = &local
	} else if options.WholeQueryCost && b.probeSnapshot == "" && orderedProbeIdentity(b.DBCtx) != "" {
		local := *b
		local.probeSnapshot = b.planningSnapshot(true)
		b = &local
	}
	cacheKey := b.optimizationCacheKey(query, design, options)
	if cached, ok := b.planCache.get(cacheKey); ok {
		return cached, nil
	}
	var estimate *QueryPlanEstimate
	var singleTablePaths []*AccessPathEstimate
	var joinCandidates []*joinMemoEntry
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
		estimate, joinCandidates, err = b.optimizeInnerJoinWithCandidates(ctx, query, design, options)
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
			if orderedProbeIdentity(b.DBCtx) != "" {
				if err := b.compareObservedMaterialization(ctx, query, design, options, singleTablePaths, estimate); err != nil {
					return nil, err
				}
			}
			b.compareParameterizedExistence(query, design, options, singleTablePaths, estimate)
			if err := b.compareOrderedSubqueryPlans(ctx, query, design, options, singleTablePaths, estimate); err != nil {
				return nil, err
			}
		}
		if options.WholeQueryCost && len(joinCandidates) != 0 {
			b.compareParameterizedExistenceForJoins(query, design, options, joinCandidates, estimate)
			if err := b.compareOrderedJoinSubqueryPlans(ctx, query, design, options, joinCandidates, estimate); err != nil {
				return nil, err
			}
		}
	}
	if options.WholeQueryCost && estimate != nil && estimate.Valid && (query.SetOp != nil || queryAggregateCount(query) > 0 || (len(query.Tables) == 1 && query.Tables[0].DerivedName != "")) {
		estimate.Warnings = uniqueCostStrings(append(estimate.Warnings,
			"whole-query work uses existing operator coefficients; added materialization, deduplication and aggregation work is not calibrated to wall time",
			"selectivity uses available marginal statistics; uniformity, predicate independence, range and overlap fallbacks do not represent observed joint statistics"))
		estimate.Confidence = math.Min(estimate.Confidence, 0.65)
	}
	if options.WholeQueryCost && len(query.Subqueries) > 0 && estimate != nil && estimate.Valid && hasWeedoutInterval(estimate.Root) {
		estimate.Confidence = math.Min(estimate.Confidence, 0.65)
		estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, weedoutCostWarning))
	}
	// Store a defensive copy through the plan cache implementation; callers also
	// receive clones on cache hits so later plan decoration cannot mutate entries.
	b.planCache.put(cacheKey, estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) applyOptimizerSwitches(options OptimizeOptions) OptimizeOptions {
	keys := make([]relation.Key, 0, len(b.TableInfos))
	for key := range b.TableInfos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Database != keys[j].Database {
			return keys[i].Database < keys[j].Database
		}
		return keys[i].Table < keys[j].Table
	})
	for _, key := range keys {
		info := b.TableInfos[key]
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
	paths := enumerateAccessPathsWithCache(b.DBCtx, resolved.Indexes, query.Table,
		TableInfoMap{TableInfos: tableInfos}, &AccessPathOptions{RequireIndex: resolved.Force, WholeQueryCost: options.WholeQueryCost}, b.SampleMatchCache())
	if len(paths) == 0 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"cost model could not enumerate an access path"}}, nil, nil
	}
	// MySQL classic chooses the table access path before charging window and
	// other root query-block operators. In sql_planner.cc the candidate's base
	// cost is compared first; Window::compute_cost() is added only after that
	// candidate has been chosen. Comparing fully wrapped plans here can therefore
	// incorrectly reject the same ref/range path that MySQL uses merely because
	// its larger prefix row count produces a larger displayed window cost.
	paths = singleTableAccessPathsWithConstraints(paths, query, info, pruning, design, options)
	var orderings, uncertain map[*AccessPathEstimate]orderProof
	if workOrderedQuery(query, options) && singlePartitionOrUnpartitioned(info, pruning) {
		orderings = make(map[*AccessPathEstimate]orderProof)
		for _, path := range paths {
			proof := singleTableOrderProof(path, query.Table, info, design, options.PlanConstraints)
			if proof.support == orderUnknown {
				if uncertain == nil {
					uncertain = make(map[*AccessPathEstimate]orderProof)
				}
				uncertain[path] = proof
			}
			if proof.support == orderSupported {
				orderings[path] = proof
			}
		}
	}
	var selectedPath *AccessPathEstimate
	var root *PlanNode
	usedGroupedWork := false
	if options.WholeQueryCost && query.Table.HasGroupBy() {
		if groupedWork := newGroupedAccessWork(query, info, options, NewCostContext(b.DBCtx).Cost); groupedWork != nil {
			selectedPath, root = groupedWork.selectPlan(query, paths)
			usedGroupedWork = root != nil
		}
	}
	if root == nil {
		selectedPath = selectClassicSingleTableAccessPath(paths)
		root = b.buildSingleTablePlan(query, design, selectedPath, info, pruning, options, orderings[selectedPath])
	}
	if root == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"cost model could not build a complete table plan"}}, nil, nil
	}
	if len(orderings) > 0 || (options.WholeQueryCost && query.Table.HasGroupBy() && !usedGroupedWork) {
		// The cheapest complete scan can lose to an index that produces the
		// requested order or grouping, with or without LIMIT. Retain the leaf
		// winner on ties and compare only complete plans in the work model.
		for _, path := range paths {
			if path == selectedPath {
				continue
			}
			supportsOrder := len(orderings[path].keys) > 0
			supportsGroup := options.WholeQueryCost && query.Table.HasGroupBy() && !usedGroupedWork &&
				singlePartitionOrUnpartitioned(info, pruning) &&
				accessPathSupportsOrderGroup(path, query.Table, query.Table.GroupFields, info, design, options.PlanConstraints, IndexScopeGroupBy)
			if !supportsOrder && !supportsGroup {
				continue
			}
			candidate := b.buildSingleTablePlan(query, design, path, info, pruning, options, orderings[path])
			if candidate != nil && candidate.TotalCost < root.TotalCost {
				root = candidate
				selectedPath = path
			}
		}
	}

	// Missing metadata matters only if giving this path the complete ORDER
	// BY can affect the winning design. Price its optimistic scan and LIMIT
	// through the same operators as the established alternatives.
	if !hasWhereSubqueries(query) {
		for path, order := range uncertain {
			possible := b.buildSingleTablePlan(query, design, path, info, pruning, options, order)
			if possible.TotalCost < root.TotalCost || possible.TotalCost == root.TotalCost && path != selectedPath {
				return &QueryPlanEstimate{UnsupportedScope: true, Unsupported: []string{missingIndexOrderEvidence}}, nil, nil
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
	info *db.TableInfo, pruning partitionPruningResult, design *PhysicalDesign, options OptimizeOptions) []*AccessPathEstimate {
	table, constraints := query.Table, options.PlanConstraints
	singlePartition := singlePartitionOrUnpartitioned(info, pruning)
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
		if !forceScope.active || !singlePartition {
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
		!query.Table.Distinct && len(query.Windows) == 0 &&
		queryAggregateCount(query) == 0
}

func hasWhereSubqueries(query *LogicalQuery) bool {
	if query == nil {
		return false
	}
	for _, subquery := range query.Subqueries {
		if subquery != nil && subquery.Query != nil && subquery.Location == "WHERE" {
			return true
		}
	}
	return false
}

func (b *InternalWhatIfBackend) buildSingleTablePlan(query *LogicalQuery, design *PhysicalDesign,
	path *AccessPathEstimate, info *db.TableInfo, pruning partitionPruningResult, options OptimizeOptions,
	order orderProof) *PlanNode {
	if query == nil || query.Table == nil || path == nil || info == nil {
		return nil
	}
	root := path.PlanNode(physicalRelationKey(query.Table), query.Table.GetRealNameL(), query.Table.GetNameL())
	boundAccessDetails(root.Details, query.Table)
	addPartitionDetails(root.Details, pruning)
	if options.WholeQueryCost && hasWhereSubqueries(query) && !query.Table.HasGroupBy() &&
		!query.Table.Distinct && len(query.Windows) == 0 && queryAggregateCount(query) == 0 {
		// A WHERE subquery or reversed semi-join may lose the outer scan's
		// order or change its filtered cardinality. Build ORDER BY and LIMIT
		// on each completed filter before comparing costs.
		root.Properties.Ordering = nil
		if stmt, ok := query.Statement.(*parser.SelectStmt); ok && stmt.OrderBy != nil &&
			query.Table.OrderFields.Len() == len(stmt.OrderBy.Items) &&
			singlePartitionOrUnpartitioned(info, pruning) &&
			len(order.keys) > 0 && (order.support == orderSupported || order.support == orderUnknown) {
			root.Properties.Ordering = order.keys
			if order.scan != "" {
				root.Details["scan_direction"] = order.scan
			}
		}
		return root
	}
	var count, offset int64
	hasLimit := false
	if limit := logicalQueryLimit(query.Statement); limit != nil {
		var countOK, offsetOK bool
		count, countOK = integerExprValue(limit.Count)
		offset, offsetOK = integerExprValue(limit.Offset)
		hasLimit = countOK && offsetOK && count >= 0 && offset >= 0
	}
	singlePartition := singlePartitionOrUnpartitioned(info, pruning)
	workOrdered := workOrderedQuery(query, options)
	orderOrdered := len(order.keys) > 0
	if !workOrdered && singlePartition && query.Table.HasOrderBy() {
		if options.WholeQueryCost {
			orderOrdered = singleTableOrderProof(path, query.Table, info, design, options.PlanConstraints).support == orderSupported
		} else {
			orderOrdered = accessPathSupportsOrderGroup(path, query.Table, query.Table.OrderFields, info,
				design, options.PlanConstraints, IndexScopeOrderBy)
		}
	}
	if workOrdered {
		root.Properties.Ordering = order.keys
		if order.scan != "" {
			root.Details["scan_direction"] = order.scan
		}
	}
	groupOrdered := singlePartition && accessPathSupportsOrderGroup(path, query.Table, query.Table.GroupFields, info,
		design, options.PlanConstraints, IndexScopeGroupBy)
	hasGroup := query.Table.HasGroupBy()
	preGroupRows := planCostRows(root)
	if options.WholeQueryCost {
		if hasGroup {
			cardinality := groupedCardinality(query.Table, info)
			root = b.applyWorkAggregation(query, root, true, cardinality.rows(root.OutputRows))
			cardinality.describe(root)
		} else {
			root = b.applyWorkAggregation(query, root, false, root.OutputRows)
		}
	} else if hasGroup {
		groupedRows := estimateGroupedRows(query.Table, info, root.OutputRows)
		if groupedRows < 1 {
			groupedRows = 1
		}
		// Group is represented as a blocking operator. Access-path enumeration is
		// responsible only for leaf cost; any required ordering is charged below.
		root = wrapPlanNode(root, PlanGroup, 0, groupedRows, true)
	}
	distinctBrokeOrder := false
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
		// DISTINCT preserves leaf scan order only when every non-constant projected
		// column is ordered as a contiguous prefix of the leaf index; otherwise
		// temporary-table deduplication disrupts leaf order.
		if !singlePartition || !distinctPreservesLeafOrder(query.Table, path, info) {
			distinctBrokeOrder = true
			orderOrdered = false
		}
	}
	preWindowRoot := root
	root = b.applyWindowOperatorsWithOptions(query, root, design, options)
	windowResorted := windowOperatorsResorted(root, preWindowRoot)
	if windowResorted {
		orderOrdered = false
	}

	needsGroupSort := hasGroup && !groupOrdered
	needsOrderSort := false
	if query.Table.HasOrderBy() {
		if hasGroup {
			if !needsGroupSort {
				// Index-streamed GROUP BY outputs in physical index order (unless
				// disrupted by DISTINCT or a window sort); eliminate the final sort
				// only when that surviving order satisfies ORDER BY columns & directions.
				needsOrderSort = !orderOrdered
			} else {
				// A blocking GROUP BY filesort can satisfy ORDER BY in one sort when
				// the columns match and neither DISTINCT nor a window sort disrupted order.
				needsOrderSort = !query.Table.OrderGroupSameColumns() || distinctBrokeOrder || windowResorted
			}
		} else {
			needsOrderSort = !orderOrdered
		}
	}
	if needsGroupSort || needsOrderSort {
		costCtx := NewCostContext(b.DBCtx)
		rowWidth := sortRowSizeBytes(info)
		sortRows := planCostRows(root)
		if !options.WholeQueryCost && hasGroup && !needsGroupSort {
			// Index-streamed GROUP BY already reduced the stream to grouped
			// rows before the post-group ORDER BY sort runs.
			sortRows = root.OutputRows
		}
		var sortCost float64
		if options.WholeQueryCost && needsGroupSort {
			// Unindexed GROUP BY sorts/groups pre-aggregation input rows rather
			// than the reduced post-group output rows.
			sortCost = estimateSortCostForOptions(costCtx, preGroupRows, rowWidth, options)
			if needsOrderSort {
				sortCost += estimateSortCostForOptions(costCtx, sortRows, rowWidth, options)
			}
		} else {
			sortCost = estimateSortCostForOptions(costCtx, sortRows, rowWidth, options)
			if !options.WholeQueryCost && hasLimit && offset < sortRows && count < sortRows-offset {
				sortCost = 0 // Preserve the legacy display-cost convention.
			}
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
			fixedRows := blockingStartupRowsExamined(root)
			streamable := root.RowsExamined - fixedRows
			if streamable <= 0 {
				rowsExamined = root.RowsExamined
			} else {
				scaled := clampRows(float64(streamable) * float64(required) / float64(costRows))
				if fixedRows >= root.RowsExamined || scaled >= root.RowsExamined-fixedRows {
					rowsExamined = root.RowsExamined
				} else {
					rowsExamined = fixedRows + scaled
				}
			}
		}
		if adjustAccess {
			// Report the consumed prefix on the access itself as well as on
			// LIMIT. Work-mode CostRows counts rows that pass residual filters.
			prefix := *root
			prefix.Details = cloneAccessPathDetails(root.Details)
			prefix.StartupCost = math.Min(root.StartupCost, total)
			prefix.TotalCost, prefix.RunCost = total, math.Max(total-prefix.StartupCost, 0)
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

// blockingStartupRowsExamined returns the portion of node.RowsExamined that
// belongs to blocking build or startup inputs and must execute completely
// before node can emit its first row under an upper LIMIT.
func blockingStartupRowsExamined(node *PlanNode) int64 {
	if node == nil || node.RowsExamined <= 0 {
		return 0
	}
	if !node.Pipeline {
		return node.RowsExamined
	}
	var fixed int64
	switch node.Operator {
	case PlanSemiJoin, PlanHashJoin, PlanScalarSubqueryOnce:
		if len(node.Children) >= 2 && node.Children[1] != nil {
			fixed += maxInt64(node.Children[1].RowsExamined, 0)
		}
		if len(node.Children) >= 1 && node.Children[0] != nil {
			fixed += blockingStartupRowsExamined(node.Children[0])
		}
	case PlanLooseScan:
		if len(node.Children) >= 2 && node.Children[1] != nil && node.Children[1].Operator == PlanLooseScan {
			fixed += maxInt64(node.Children[1].RowsExamined, 0)
			if node.Children[0] != nil {
				fixed += blockingStartupRowsExamined(node.Children[0])
			}
		} else if len(node.Children) >= 1 && node.Children[0] != nil {
			fixed += blockingStartupRowsExamined(node.Children[0])
		}
	case PlanNestedLoopJoin, PlanLeftOuterJoin, PlanRightOuterJoin, PlanBatchedKeyAccess, PlanFirstMatch, PlanCorrelatedSubquery:
		if len(node.Children) >= 1 && node.Children[0] != nil {
			fixed += blockingStartupRowsExamined(node.Children[0])
		}
	case PlanFilter, PlanLimit, PlanCTEInline:
		if len(node.Children) >= 1 && node.Children[0] != nil {
			fixed += blockingStartupRowsExamined(node.Children[0])
		}
	}
	return minInt64(fixed, node.RowsExamined)
}

func distinctPreservesLeafOrder(table *explain.VirtualTable, path *AccessPathEstimate, info *db.TableInfo) bool {
	if table == nil || path == nil || table.HasWildcardProjection || table.SelectFields == nil || table.SelectFields.Len() == 0 ||
		len(path.UsedIndexes) != 1 {
		return false
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
		return false
	}
	var idx *db.VirtualIndex
	usedName := path.UsedIndexes[0].Name
	for _, candidate := range path.indexes {
		if candidate != nil && strings.EqualFold(candidate.Name, usedName) {
			idx = candidate
			break
		}
	}
	if idx == nil || len(idx.ColumnsL) == 0 || idx.PartOrder(0).Unordered {
		return false
	}
	constants := fixedOrderColumns(table, info)
	needed := make(map[string]bool)
	for _, field := range table.SelectFields.All() {
		if field == nil || field.IsExpr || field.Name() == "" {
			return false
		}
		col := field.Name()
		if constants[col] {
			continue
		}
		needed[col] = true
	}
	if len(needed) == 0 {
		return true
	}
	// Every non-constant projected column must appear within the leading
	// full-width ordered key prefix (skipping constant equality columns).
	matched := 0
	for i, col := range idx.ColumnsL {
		part := idx.PartOrder(i)
		if part.Expression || part.Unordered || (part.WidthKnown && !part.FullWidth) {
			break
		}
		if constants[col] {
			continue
		}
		if needed[col] {
			delete(needed, col)
			matched++
			if len(needed) == 0 {
				return true
			}
			continue
		}
		break
	}
	return len(needed) == 0 && matched > 0
}

func windowOperatorsResorted(root, stop *PlanNode) bool {
	for node := root; node != nil && node != stop; {
		if node.Operator == PlanWindow {
			if reused, ok := node.Details["sort_reused"].(bool); !ok || !reused {
				return true
			}
		}
		if len(node.Children) == 0 {
			break
		}
		node = node.Children[0]
	}
	return false
}

func accessPathSupportsOrderGroup(path *AccessPathEstimate, table *explain.VirtualTable,
	items *explain.VirtualFieldSet, info *db.TableInfo, design *PhysicalDesign,
	constraints *PlanConstraints, scope IndexUseScope) bool {
	if path == nil || table == nil || items == nil || items.Len() == 0 || len(path.UsedIndexes) != 1 {
		return false
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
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
	return estimateVirtualTableOutputRowsWithCache(table, info, nil)
}

func estimateVirtualTableOutputRowsWithCache(table interface {
	GetWhereExpr() parser.ExprNode
	GetWhereDNF() *explain.DNFResult
}, info *db.TableInfo, cache *db.SampleMatchCache) int64 {
	if table == nil || info == nil {
		return 0
	}
	rows := info.GetTableRows()
	if rows <= 0 {
		return 0
	}
	selectivity := estimateExprTreeSelectivityWithCache(table.GetWhereExpr(), info, cache)
	if table.GetWhereExpr() == nil && table.GetWhereDNF() != nil {
		selectivity = estimateDNFLogicalSelectivityWithCache(table.GetWhereDNF(), info, cache)
	}
	return minInt64(rows, int64(math.Max(float64(rows)*clampSelectivity(selectivity), 1)))
}

func estimateDNFLogicalSelectivity(dnf *explain.DNFResult, info *db.TableInfo) float64 {
	return estimateDNFLogicalSelectivityWithCache(dnf, info, nil)
}

func estimateDNFLogicalSelectivityWithCache(dnf *explain.DNFResult, info *db.TableInfo, cache *db.SampleMatchCache) float64 {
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
				conditionSelectivity = estimateExprTreeSelectivityWithCache(condition.Expr, info, cache)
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
			andSelectivity *= clampSelectivity(estimateExprTreeSelectivityWithCache(condition, info, cache))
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

func singlePartitionOrUnpartitioned(info *db.TableInfo, pruning partitionPruningResult) bool {
	if len(pruning.Selected) > 1 {
		return false
	}
	if info != nil && info.Meta != nil && len(info.Meta.Partitions) > 1 && len(pruning.Selected) == 0 {
		return false
	}
	return true
}

func outerLeafMatchesPath(root *PlanNode, table *explain.VirtualTable, path *AccessPathEstimate) bool {
	if root == nil || table == nil || path == nil || len(path.UsedIndexes) != 1 {
		return false
	}
	leaf := root
	for len(leaf.Children) > 0 && leaf.Children[0] != nil {
		leaf = leaf.Children[0]
	}
	if leaf.Operator != PlanIndexScan || len(leaf.UsedIndexes) != 1 {
		return false
	}
	if table.QueryBlockID > 0 {
		qbID, ok := planDetailInt64(leaf.Details, "query_block_id")
		if !ok || qbID != int64(table.QueryBlockID) {
			return false
		}
	}
	return leaf.Details["table"] == table.GetRealNameL() &&
		strings.EqualFold(leaf.UsedIndexes[0].Name, path.UsedIndexes[0].Name) &&
		leaf.Details["access_method"] == string(path.AccessMethod)
}

func (b *InternalWhatIfBackend) compareOrderedSubqueryPlans(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions, paths []*AccessPathEstimate, estimate *QueryPlanEstimate) error {
	if query == nil || query.Table == nil || !workOrderedQuery(query, options) || !hasWhereSubqueries(query) ||
		estimate == nil || !estimate.Valid || estimate.Root == nil {
		return nil
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 ||
		query.Table.OrderFields.Len() != len(stmt.OrderBy.Items) {
		return nil
	}
	info := b.tableInfoForVirtual(query.Table)
	if info == nil {
		return nil
	}
	scopedInfo, pruning, err := scopeTableInfoForPartitions(query.Table, info)
	if err != nil {
		return nil
	}
	info = scopedInfo
	if !singlePartitionOrUnpartitioned(info, pruning) {
		return nil
	}
	type uncertainPath struct {
		path  *AccessPathEstimate
		proof orderProof
	}
	var uncertain []uncertainPath
	for _, path := range paths {
		if path == nil || path.OutputRows <= 0 {
			continue
		}
		proof := singleTableOrderProof(path, query.Table, info, design, options.PlanConstraints)
		if proof.support == orderUnsupported {
			continue
		}
		if proof.support == orderUnknown {
			uncertain = append(uncertain, uncertainPath{path: path, proof: proof})
			continue
		}
		candRoot := b.buildSingleTablePlan(query, design, path, info, pruning, options, proof)
		if candRoot == nil {
			continue
		}
		candWarnings := make([]string, 0, len(estimate.Warnings)+len(path.Warnings)+1)
		candWarnings = append(candWarnings, estimate.Warnings...)
		if pruning.Warning != "" {
			candWarnings = append(candWarnings, pruning.Warning)
		}
		candWarnings = append(candWarnings, path.Warnings...)
		candEstimate := &QueryPlanEstimate{Valid: true, Root: candRoot, Confidence: estimate.Confidence, Warnings: uniqueCostStrings(candWarnings)}
		candEstimate, err := b.attachSubqueryPlans(ctx, query, design, candEstimate, options)
		if err != nil {
			return err
		}
		if candEstimate == nil || !candEstimate.Valid || candEstimate.Root == nil {
			continue
		}
		if candEstimate.Root.TotalCost < estimate.Root.TotalCost {
			recordCompetingCostLowerBound(candEstimate.Root, estimate.Root)
			*estimate = *candEstimate
		} else {
			recordCompetingCostLowerBound(estimate.Root, candEstimate.Root)
		}
	}
	// Evaluate unknown-order candidates only after the best confirmed plan is
	// established so missing metadata fails closed iff it can change the winner.
	for _, cand := range uncertain {
		candRoot := b.buildSingleTablePlan(query, design, cand.path, info, pruning, options, cand.proof)
		if candRoot == nil {
			continue
		}
		candEstimate := &QueryPlanEstimate{Valid: true, Root: candRoot, Confidence: estimate.Confidence}
		candEstimate, err := b.attachSubqueryPlans(ctx, query, design, candEstimate, options)
		if err != nil {
			return err
		}
		if candEstimate == nil || !candEstimate.Valid || candEstimate.Root == nil {
			continue
		}
		if candEstimate.Root.TotalCost < estimate.Root.TotalCost ||
			(candEstimate.Root.TotalCost == estimate.Root.TotalCost && !outerLeafMatchesPath(estimate.Root, query.Table, cand.path)) {
			*estimate = QueryPlanEstimate{
				UnsupportedScope: true,
				Unsupported:      []string{missingIndexOrderEvidence},
			}
			return nil
		}
	}
	return nil
}

func (b *InternalWhatIfBackend) compareOrderedJoinSubqueryPlans(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions, joinCandidates []*joinMemoEntry, estimate *QueryPlanEstimate) error {
	if query == nil || len(query.Tables) < 2 || query.Root == nil || !query.Root.HasOrderBy() ||
		estimate == nil || !estimate.Valid || estimate.Root == nil {
		return nil
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 {
		return nil
	}
	for _, entry := range joinCandidates {
		if entry == nil || entry.plan == nil {
			continue
		}
		if _, ordered := orderedJoinPlan(query, entry.plan, design, options); !ordered {
			continue
		}
		candRoot := b.applyJoinRootOperatorsWithOptions(query, entry.plan, design, options)
		if candRoot == nil {
			continue
		}
		candEstimate := &QueryPlanEstimate{
			Valid:      true,
			Root:       candRoot,
			Confidence: entry.confidence,
			Warnings:   append([]string(nil), entry.warnings...),
		}
		candEstimate, err := b.attachSubqueryPlans(ctx, query, design, candEstimate, options)
		if err != nil {
			return err
		}
		if candEstimate == nil || !candEstimate.Valid || candEstimate.Root == nil {
			continue
		}
		if entry.sharedCTE != nil && entry.sharedCTE.producer != nil && entry.sharedCTE.cte != nil {
			candEstimate.Root = b.wrapSharedCTEMaterialization(candEstimate.Root, entry.sharedCTE.producer, entry.sharedCTE.cte)
			candEstimate.Confidence = minFloat(candEstimate.Confidence, entry.sharedCTE.producer.Confidence)
			candEstimate.Warnings = uniqueCostStrings(append(candEstimate.Warnings, entry.sharedCTE.producer.Warnings...))
			finalizePlanEstimate(candEstimate)
		}
		if candEstimate.Root.TotalCost < estimate.Root.TotalCost {
			recordCompetingCostLowerBound(candEstimate.Root, estimate.Root)
			*estimate = *candEstimate
		} else {
			recordCompetingCostLowerBound(estimate.Root, candEstimate.Root)
		}
	}
	return nil
}
