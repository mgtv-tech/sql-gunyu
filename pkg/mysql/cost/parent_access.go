package cost

import (
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// selectParentAccessPath compares costs in the parent's context without
// allocating a plan for every legal child access path.
func selectParentAccessPath(paths []*AccessPathEstimate, score func(*AccessPathEstimate) float64) *AccessPathEstimate {
	var best *AccessPathEstimate
	bestCost := math.Inf(1)
	for _, path := range paths {
		if path == nil {
			continue
		}
		total := score(path)
		if total < 0 || math.IsNaN(total) || math.IsInf(total, 0) {
			continue
		}
		if best == nil || total < bestCost ||
			(total == bestCost && accessPathIdentity(path) < accessPathIdentity(best)) {
			best, bestCost = path, total
		}
	}
	return best
}

type groupedAccessWork struct {
	info        *db.TableInfo
	model       *costModel
	keys        []string
	keySet      map[string]bool
	varyingKeys map[string]bool
	fixedKeys   map[string]bool
	rangeKeys   map[string]bool
	aggregates  int
}

// newGroupedAccessWork models single-table GROUP BY with streaming-compatible
// non-DISTINCT aggregates (or pure deduplicating GROUP BY without aggregates)
// across one or more full-width columns of any ordered data type.
// Both strategies below consume all input. The model assumes in-memory group
// state and makes no claim about startup or a parent LIMIT.
func newGroupedAccessWork(query *LogicalQuery, info *db.TableInfo, options OptimizeOptions, model *costModel) *groupedAccessWork {
	if !options.WholeQueryCost || !query.Table.HasGroupBy() || len(query.Subqueries) != 0 ||
		!query.Table.IsPhysical() || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") ||
		len(info.Meta.Partitions) != 0 || info.Stats == nil ||
		!info.Stats.MySQLVersion.GEV8() ||
		(options.PlanConstraints != nil && len(options.PlanConstraints.IndexHints) != 0) {
		return nil
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.GroupBy == nil || stmt.GroupBy.Rollup || len(stmt.GroupBy.Items) == 0 ||
		stmt.Fields == nil || stmt.Distinct || stmt.Having != nil || stmt.OrderBy != nil ||
		stmt.Limit != nil || queryCalculatesFoundRows(query) || stmt.LockInfo != nil {
		return nil
	}
	if opts := stmt.SelectStmtOpts; opts != nil && (opts.SQLBigResult || opts.SQLSmallResult || opts.SQLBufferResult) {
		return nil
	}
	fields := query.Table.GroupFields.All()
	if len(fields) == 0 || len(fields) != len(stmt.GroupBy.Items) {
		return nil
	}
	keys := make([]string, 0, len(fields))
	keySet := make(map[string]bool, len(fields))
	for _, field := range fields {
		if field == nil || field.IsExpr {
			return nil
		}
		key := strings.ToLower(field.Name())
		if key == "" || info.GetColumn(key) == nil {
			return nil
		}
		if !keySet[key] {
			keySet[key] = true
			keys = append(keys, key)
		}
	}
	counts := 0
	for _, field := range stmt.Fields.Fields {
		if field == nil {
			return nil
		}
		switch expr := field.Expr.(type) {
		case *parser.AggregateFuncExpr:
			if !supportedGroupedAggregate(expr, info) {
				return nil
			}
			counts++
		case *parser.ColumnNameExpr:
			if expr.Name == nil || !keySet[strings.ToLower(expr.Name.Name.L)] {
				return nil
			}
		default:
			return nil
		}
	}
	fixed := fixedOrderColumns(query.Table, info)
	varying := make(map[string]bool, len(keys))
	rangeKeys := make(map[string]bool, len(keys))
	dnf := query.Table.GetWhereDNF()
	for _, key := range keys {
		if !fixed[key] {
			varying[key] = true
		}
		if singleGroupKeyInterval(dnf, key, fixed) {
			rangeKeys[key] = true
		}
	}
	return &groupedAccessWork{
		info:        info,
		model:       model,
		keys:        keys,
		keySet:      keySet,
		varyingKeys: varying,
		fixedKeys:   fixed,
		rangeKeys:   rangeKeys,
		aggregates:  counts,
	}
}

func supportedGroupedAggregate(expr *parser.AggregateFuncExpr, info *db.TableInfo) bool {
	if expr == nil || expr.Distinct || len(expr.Args) != 1 {
		return false
	}
	fn := strings.ToLower(expr.F)
	switch arg := expr.Args[0].(type) {
	case *parser.ValueExpr:
		return fn == "count" && !arg.IsNull()
	case *parser.ColumnNameExpr:
		if arg.Name == nil || info.GetColumn(arg.Name.Name.L) == nil {
			return false
		}
		switch fn {
		case "count", "sum", "min", "max", "avg":
			return true
		}
	}
	return false
}

// A conjunction with a single range (or fixed equality) on the grouping key
// describes one contiguous interval after any fixed index prefix. Residual
// filters on other columns filter that ordered stream without breaking group
// contiguity. Multi-branch DNFs and IN lists on the grouping key need separate
// ordering evidence for their individual traversals.
func singleGroupKeyInterval(dnf *explain.DNFResult, key string, fixed map[string]bool) bool {
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return false
	}
	conjunct := dnf.Conjuncts[0]
	hasBound := fixed[key]
	for _, cond := range conjunct.OpConditions.Data() {
		if cond == nil {
			return false
		}
		if cond.ColumnL != key {
			continue
		}
		switch cond.Code {
		case explain.OpConditionCodeRange:
			if cond.Value == nil {
				return false
			}
			hasBound = true
		case explain.OpConditionCodeEq:
			if cond.Value == nil {
				return false
			}
			hasBound = true
		default:
			return false
		}
	}
	return hasBound
}

func (work *groupedAccessWork) cost(path *AccessPathEstimate, groups int64) (operatorCost float64, streaming bool) {
	if path.OutputRows == 0 {
		return 0, false
	}
	inputRows := float64(path.OutputRows)
	aggUpdates := float64(max(work.aggregates, 1))
	operatorCost = inputRows * (aggUpdates*work.model.RowEvaluateCost + work.model.KeyCompareCost)
	streaming = work.suppliesGroup(path)
	if !streaming {
		operatorCost += work.model.MemoryTempTableCreateCost +
			(inputRows+float64(groups))*work.model.MemoryTempTableRowCost
	}
	return operatorCost, streaming
}

func (work *groupedAccessWork) suppliesGroup(path *AccessPathEstimate) bool {
	isRange := false
	switch path.AccessMethod {
	case AccessMethodIndexScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodConstRow:
	case AccessMethodIndexRangeScan:
		isRange = true
	default:
		return false
	}
	if len(path.UsedIndexes) != 1 {
		return false
	}
	// An index can use any permutation/direction of the varying grouping keys,
	// provided every preceding and grouping key part is full-width, ordered,
	// and any preceding non-grouping column is fixed by a single equality.
	var index *db.VirtualIndex
	if len(path.indexes) == 1 {
		index = path.indexes[0]
	}
	matchedVarying := make(map[string]bool, len(work.varyingKeys))
	hasContiguousRange := false
	for i, key := range path.Properties.Ordering {
		if index != nil {
			if index.PartOrder(i).Unordered || !work.info.IndexPartCoversValue(index, i) {
				return false
			}
		}
		col := strings.ToLower(key.Column)
		if work.varyingKeys[col] {
			matchedVarying[col] = true
			if work.rangeKeys[col] {
				hasContiguousRange = true
			}
			if len(matchedVarying) == len(work.varyingKeys) {
				return !isRange || hasContiguousRange
			}
			continue
		}
		if work.fixedKeys[col] {
			if len(work.varyingKeys) == 0 && work.keySet[col] {
				return !isRange || work.rangeKeys[col]
			}
			continue
		}
		return false
	}
	return len(work.varyingKeys) == 0 && (!isRange || len(work.rangeKeys) > 0)
}

func (work *groupedAccessWork) selectPlan(query *LogicalQuery, paths []*AccessPathEstimate) (*AccessPathEstimate, *PlanNode) {
	cardinality := groupedCardinality(query.Table, work.info)
	groups := func(path *AccessPathEstimate) int64 { return cardinality.rows(path.OutputRows) }
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		operatorCost, _ := work.cost(path, groups(path))
		return path.TotalCost + operatorCost
	})
	if path == nil {
		return nil, nil
	}
	output := groups(path)
	operatorCost, streaming := work.cost(path, output)
	key := physicalRelationKey(query.Table)
	child := path.PlanNode(key, query.Table.GetRealNameL(), query.Table.GetNameL())
	boundAccessDetails(child.Details, query.Table)
	plan := wrapPlanNode(child, PlanGroup, operatorCost, output, true)
	plan.CostRows = output
	strategy := "TEMP_GROUP"
	if streaming {
		strategy = "STREAM_GROUP"
	}
	plan.Details = map[string]any{
		"strategy": strategy, "input_rows": path.OutputRows, "operator_cost": operatorCost,
	}
	cardinality.describe(plan)
	return path, plan
}
