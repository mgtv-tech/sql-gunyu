package cost

import (
	"math"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// AccessPathOptions controls leaf access-path enumeration. Upper relational
// operators such as sort, group, join, and subquery execution are deliberately
// outside this layer.
type AccessPathOptions struct {
	// WholeQueryCost uses observed filtering evidence for recommendation work.
	WholeQueryCost bool
	// RequireIndex models FORCE INDEX-style evaluation. A table scan remains the
	// fallback when no legal index path can be constructed.
	RequireIndex bool
}

// AccessPathEstimate is the native leaf-plan representation consumed by the
// whole-query optimizer. QueryCost is retained only as a compatibility view at
// the package boundary.
type AccessPathEstimate struct {
	AccessMethod AccessMethod
	StartupCost  float64
	RunCost      float64
	TotalCost    float64
	IOCost       float64
	CPUCost      float64

	OutputRows   int64
	CostRows     int64
	RowsExamined int64
	Filtered     float64

	IndexUsed   string
	UsedIndexes []IndexRef
	Properties  PhysicalProperties
	Details     map[string]any
	Warnings    []string

	indexes    []*db.VirtualIndex
	queryCost  *QueryCost
	impossible bool
}

// EnumerateAccessPaths returns all materially distinct table access paths that
// are legal under the supplied physical design. It does not choose a winner;
// callers select paths at the planner phase where MySQL compares them. In
// particular, the classic optimizer chooses a single-table access path before
// adding window query-block cost, while join planning can retain alternatives.
func EnumerateAccessPaths(dbCtx *db.DBContext, indexes []*db.VirtualIndex,
	table *explain.VirtualTable, tableInfo TableInfoMap, options *AccessPathOptions) []*AccessPathEstimate {
	var cache *db.SampleMatchCache
	if dbCtx != nil {
		cache = dbCtx.SampleMatchCache()
	}
	return enumerateAccessPathsWithCache(dbCtx, indexes, table, tableInfo, options, cache)
}

func enumerateAccessPathsWithCache(dbCtx *db.DBContext, indexes []*db.VirtualIndex,
	table *explain.VirtualTable, tableInfo TableInfoMap, options *AccessPathOptions,
	sampleCache *db.SampleMatchCache) []*AccessPathEstimate {

	if table == nil || tableInfo.Len() == 0 || table.GetTable() == nil {
		return nil
	}
	if options == nil {
		options = &AccessPathOptions{}
	}

	info := tableInfo.GetTableInfoFor(table)
	if info == nil || !info.HasStats() || info.GetTableRows() <= 0 {
		return nil
	}

	costCtx := NewCostContext(dbCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	if sampleCache != nil {
		costCtx.sampleCache = sampleCache
	}
	cache := costCtx.sampleMatchCache()
	predicates := scopeAccessPredicates(table, options.WholeQueryCost)
	whereDNF := predicates.dnf
	var logicalRows int64
	if options.WholeQueryCost {
		var impossible bool
		logicalRows, impossible = predicates.workRowsWithCache(info, cache)
		if impossible {
			return []*AccessPathEstimate{{TotalCost: costCtx.Cost.RowEvaluateCost,
				StartupCost: costCtx.Cost.RowEvaluateCost, impossible: true}}
		}
	} else if predicates.deferred {
		logicalRows = clampRows(float64(info.GetTableRows()) * estimateDNFLogicalSelectivityWithCache(whereDNF, info, cache))
	} else {
		logicalRows = maxInt64(estimateVirtualTableOutputRowsWithCache(table, info, cache), 1)
	}

	paths := make([]*AccessPathEstimate, 0, len(indexes)+2)
	addCost := func(qc *QueryCost, pathIndexes []*db.VirtualIndex, warnings ...string) {
		if qc == nil || qc.TotalCost <= 0 {
			return
		}
		path := accessPathFromQueryCost(qc, logicalRows, physicalRelationKey(table), table.GetRealNameL(), pathIndexes)
		if options.WholeQueryCost {
			path.Details["display_cost_rows"] = path.CostRows
			path.Details["work_rows_source"] = "logical_filter_estimate"
			path.CostRows = logicalRows
		}
		path.Warnings = append(path.Warnings, warnings...)
		paths = appendDistinctAccessPath(paths, path)
	}

	// DNF overflow means the expanded predicate is incomplete. Do not reuse the
	// old recursive estimator: retain only conservative scan paths and report the
	// loss of predicate-level index enumeration to the plan layer.
	overflow := whereDNF != nil && whereDNF.Overflow
	warnings := []string(nil)
	if overflow {
		warnings = []string{"predicate DNF exceeded enumeration limits; predicate index paths were skipped conservatively"}
	}

	if !overflow {
		for _, index := range indexes {
			if index == nil {
				continue
			}
			qc := evaluateBestIndexAccessCost(costCtx, []*db.VirtualIndex{index},
				whereDNF, table, info)
			addCost(qc, []*db.VirtualIndex{index})
		}
		if len(indexes) > 1 {
			qc := evaluateBestIndexAccessCost(costCtx, indexes,
				whereDNF, table, info)
			addCost(qc, indexes)
		}
	}

	// Full index scans are separate candidates when the query explicitly needs
	// ORDER/GROUP properties, or when there is no filtering predicate. For a
	// filtered query, the historical display-cost mode excludes covering-only
	// alternatives to preserve range/window prefix calibration. Work mode keeps
	// those legal alternatives and lets their complete costs compete.
	var scanSelectivity float64
	switch {
	case predicates.fullPopulation:
		scanSelectivity = 1
	case predicates.deferred:
		scanSelectivity = estimateDNFLogicalSelectivity(whereDNF, nil)
	default:
		scanSelectivity = accessPathScanSelectivity(table)
	}
	filteredRows := int64(math.Max(float64(info.GetTableRows())*scanSelectivity, 1))
	enumerateFullIndexScans := table.HasOrderBy() || table.HasGroupBy() ||
		table.GetWhereExpr() == nil || !dnfFiltersRows(whereDNF) || options.RequireIndex
	if enumerateFullIndexScans || options.WholeQueryCost {
		for _, index := range indexes {
			if index == nil {
				continue
			}
			covering := isCoveringIndex(table, index, info)
			if !enumerateFullIndexScans && !covering {
				continue
			}
			scanRows := filteredRows
			if options.WholeQueryCost && !covering {
				// Full scans have no modeled index condition pushdown. A
				// residual predicate can require fetching every table row.
				scanRows = info.GetTableRows()
			}
			qc := estimateIndexScanCost80(costCtx, index, info, scanSelectivity, scanRows, covering)
			addCost(qc, []*db.VirtualIndex{index}, warnings...)
		}
	}

	// FORCE INDEX-style callers exclude the scan only when at least one legal
	// index path exists. Ordinary what-if optimization always keeps the baseline
	// table scan as a legal candidate.
	if !options.RequireIndex || len(paths) == 0 {
		qc := estimateTableScanCost80(costCtx, info, scanSelectivity, filteredRows)
		addCost(qc, nil, warnings...)
	}

	sort.SliceStable(paths, func(i, j int) bool {
		if options.WholeQueryCost && paths[i].TotalCost == paths[j].TotalCost {
			return len(paths[i].UsedIndexes) < len(paths[j].UsedIndexes)
		}
		return paths[i].TotalCost < paths[j].TotalCost
	})
	return paths
}

func accessPathDNFWithoutDeferredPredicates(dnf *explain.DNFResult, deferPredicate func(parser.ExprNode) bool) (*explain.DNFResult, bool) {
	if dnf == nil {
		return nil, false
	}
	filtered := dnf.Clone()
	removed := false
	for _, conjunct := range filtered.Conjuncts {
		if conjunct == nil {
			continue
		}
		conditions := conjunct.Conditions[:0]
		for _, condition := range conjunct.Conditions {
			if deferPredicate(condition) {
				removed = true
				continue
			}
			conditions = append(conditions, condition)
		}
		conjunct.Conditions = conditions
		before := conjunct.OpConditions.Len()
		conjunct.OpConditions = conjunct.OpConditions.Filter(func(_ int, condition *explain.OpCondition) bool {
			return condition == nil || !deferPredicate(condition.Expr)
		})
		removed = removed || conjunct.OpConditions.Len() != before
		before = conjunct.OtherConditions.Len()
		conjunct.OtherConditions = conjunct.OtherConditions.Filter(func(_ int, condition parser.ExprNode) bool {
			return !deferPredicate(condition)
		})
		removed = removed || conjunct.OtherConditions.Len() != before
	}
	if removed {
		filtered.OriginalExpr = nil
	}
	return filtered, removed
}

func dnfFiltersRows(dnf *explain.DNFResult) bool {
	if dnf == nil || len(dnf.Conjuncts) == 0 {
		return false
	}
	for _, conjunct := range dnf.Conjuncts {
		if conjunct == nil || (conjunct.OpConditions.Len() == 0 && conjunct.OtherConditions.Len() == 0) {
			return false
		}
	}
	return true
}

// BestAccessPath returns the cheapest leaf path. This is also the selection
// order used by MySQL classic single-table planning before window query-block
// cost is attached to the chosen plan.
func BestAccessPath(paths []*AccessPathEstimate) *AccessPathEstimate {
	var best *AccessPathEstimate
	for _, path := range paths {
		if path == nil || path.TotalCost <= 0 {
			continue
		}
		if best == nil || path.TotalCost < best.TotalCost {
			best = path
		}
	}
	return best
}

// EstimateBestAccessPathCost exposes the cheapest enumerated leaf path through
// QueryCost for local index scoring. Whole-query optimization consumes the full
// AccessPathEstimate set instead.
func EstimateBestAccessPathCost(dbCtx *db.DBContext, indexes []*db.VirtualIndex,
	table *explain.VirtualTable, tableInfo TableInfoMap, options *AccessPathOptions) *QueryCost {

	best := BestAccessPath(EnumerateAccessPaths(dbCtx, indexes, table, tableInfo, options))
	if best == nil {
		return &QueryCost{}
	}
	return best.QueryCost()
}

// PlanNode builds the leaf node consumed by the whole-query optimizer.
func (p *AccessPathEstimate) PlanNode(relation explain.RelationKey, table, alias string) *PlanNode {
	if p == nil {
		return nil
	}
	if p.impossible {
		return &PlanNode{Operator: PlanValues, TotalCost: p.TotalCost, StartupCost: p.StartupCost,
			Details: map[string]any{"reason": "predicate cannot be true"}}
	}
	details := cloneAccessPathDetails(p.Details)
	details["table"] = table
	details["database"] = relation.Database
	details["alias"] = alias
	details["access_method"] = string(p.AccessMethod)
	details["index_used"] = p.IndexUsed
	operator := PlanTableScan
	if p.AccessMethod != AccessMethodTableScan {
		operator = PlanIndexScan
	}
	return &PlanNode{
		Operator:     operator,
		StartupCost:  p.StartupCost,
		RunCost:      p.RunCost,
		TotalCost:    p.TotalCost,
		OutputRows:   p.OutputRows,
		CostRows:     p.CostRows,
		RowsExamined: p.RowsExamined,
		Properties:   p.Properties,
		UsedIndexes:  append([]IndexRef(nil), p.UsedIndexes...),
		Details:      details,
		Pipeline:     true,
	}
}

// boundAccessDetails annotates a new access node with the SQL block of the
// relation it reads. Some callers build plans without a bound SQL relation.
func boundAccessDetails(details map[string]any, table *explain.VirtualTable) map[string]any {
	if table != nil && table.QueryBlockID > 0 {
		details["query_block_id"] = table.QueryBlockID
	}
	return details
}

// QueryCost returns a defensive compatibility copy.
func (p *AccessPathEstimate) QueryCost() *QueryCost {
	if p == nil {
		return nil
	}
	if p.queryCost != nil {
		return cloneQueryCost(p.queryCost)
	}
	indexes := make([]string, 0, len(p.UsedIndexes))
	for _, index := range p.UsedIndexes {
		indexes = append(indexes, index.Name)
	}
	return &QueryCost{
		TotalCost: p.TotalCost, IOCost: p.IOCost, CPUCost: p.CPUCost,
		EstimatedRows: p.RowsExamined, AccessMethod: p.AccessMethod,
		IndexUsed: p.IndexUsed, indexesUsed: indexes, Filtered: p.Filtered,
		RowsExaminedPerScan: p.RowsExamined, RowsProducedPerJoin: p.OutputRows,
	}
}

func accessPathFromQueryCost(qc *QueryCost, logicalRows int64, relation explain.RelationKey, table string,
	indexes []*db.VirtualIndex) *AccessPathEstimate {

	rowsExamined := qc.RowsExaminedPerScan
	if rowsExamined <= 0 {
		rowsExamined = qc.EstimatedRows
	}
	costRows := qc.RowsProducedPerJoin
	if costRows <= 0 {
		costRows = logicalRows
	}
	startup := float64(0)
	if qc.AccessMethod != AccessMethodTableScan {
		startup = math.Min(qc.IOCost, math.Max(qc.TotalCost*0.1, 0))
	}
	used := make([]IndexRef, 0, len(qc.MatchedIndexes()))
	usedNames := make(map[string]bool, len(qc.MatchedIndexes()))
	for _, name := range qc.MatchedIndexes() {
		used = append(used, IndexRef{Relation: relation, Table: table, Name: name})
		usedNames[strings.ToLower(name)] = true
	}
	selectedIndexes := make([]*db.VirtualIndex, 0, len(usedNames))
	for _, index := range indexes {
		if index != nil && usedNames[strings.ToLower(index.Name)] {
			selectedIndexes = append(selectedIndexes, index)
		}
	}
	properties := PhysicalProperties{}
	if len(selectedIndexes) == 1 && len(used) == 1 {
		idx := selectedIndexes[0]
		if !idx.PartOrder(0).Unordered {
			for i, column := range idx.ColumnsL {
				part := idx.PartOrder(i)
				if part.Unordered || part.Expression || (part.WidthKnown && !part.FullWidth) {
					break
				}
				properties.Ordering = append(properties.Ordering, OrderKey{Table: table, Column: column, Direction: part.Direction})
			}
		}
	}
	return &AccessPathEstimate{
		AccessMethod: qc.AccessMethod,
		StartupCost:  startup,
		RunCost:      math.Max(qc.TotalCost-startup, 0),
		TotalCost:    qc.TotalCost,
		IOCost:       qc.IOCost,
		CPUCost:      qc.CPUCost,
		OutputRows:   logicalRows,
		CostRows:     maxInt64(costRows, 1),
		RowsExamined: rowsExamined,
		Filtered:     qc.Filtered,
		IndexUsed:    qc.IndexUsed,
		UsedIndexes:  used,
		Properties:   properties,
		Details:      map[string]any{"cost_details": qc.Details},
		indexes:      selectedIndexes,
		queryCost:    cloneQueryCost(qc),
	}
}

func accessPathScanSelectivity(table *explain.VirtualTable) float64 {
	if table == nil {
		return 1
	}
	if table.GetWhereExpr() != nil {
		return estimateExprTreeSelectivity(table.GetWhereExpr(), nil)
	}
	if table.GetWhereDNF() != nil && !table.GetWhereDNF().Overflow {
		return estimateDNFLogicalSelectivity(table.GetWhereDNF(), nil)
	}
	return 1
}

func appendDistinctAccessPath(paths []*AccessPathEstimate, candidate *AccessPathEstimate) []*AccessPathEstimate {
	if candidate == nil {
		return paths
	}
	key := accessPathIdentity(candidate)
	for i, existing := range paths {
		if accessPathIdentity(existing) != key {
			continue
		}
		if candidate.TotalCost < existing.TotalCost {
			paths[i] = candidate
		}
		return paths
	}
	return append(paths, candidate)
}

func accessPathIdentity(path *AccessPathEstimate) string {
	if path == nil {
		return ""
	}
	names := make([]string, 0, len(path.UsedIndexes))
	for _, index := range path.UsedIndexes {
		names = append(names, strings.ToLower(index.Name))
	}
	sort.Strings(names)
	return string(path.AccessMethod) + "|" + strings.Join(names, ",")
}

func cloneQueryCost(cost *QueryCost) *QueryCost {
	if cost == nil {
		return nil
	}
	clone := *cost
	clone.indexesUsed = append([]string(nil), cost.indexesUsed...)
	clone.JoinCosts = append([]JoinCost(nil), cost.JoinCosts...)
	clone.SubqueryCosts = append([]SubqueryCost(nil), cost.SubqueryCosts...)
	return &clone
}

func cloneAccessPathDetails(details map[string]any) map[string]any {
	clone := make(map[string]any, len(details)+4)
	for key, value := range details {
		clone[key] = value
	}
	return clone
}
