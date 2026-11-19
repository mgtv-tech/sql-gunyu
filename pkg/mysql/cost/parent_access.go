package cost

import (
	"math"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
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
	info      *db.TableInfo
	model     *costModel
	key       string
	fixedKeys map[string]bool
	keyRange  bool
}

// newGroupedAccessWork limits the comparison to a single full-width numeric
// group key and direct COUNT of a non-NULL constant (including COUNT(*)).
// Both strategies below consume all input. The model assumes in-memory group
// state and makes no claim about startup or a parent LIMIT.
func newGroupedAccessWork(query *LogicalQuery, info *db.TableInfo, options OptimizeOptions, model *costModel) *groupedAccessWork {
	if !options.WholeQueryCost || !query.Table.HasGroupBy() || len(query.Subqueries) != 0 ||
		!query.Table.IsPhysical() || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") ||
		len(info.Meta.Partitions) != 0 || info.Stats == nil ||
		!info.Stats.MySQLVersion.IsMySQL() || info.Stats.MySQLVersion.Major != 8 ||
		(options.PlanConstraints != nil && len(options.PlanConstraints.IndexHints) != 0) {
		return nil
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.GroupBy == nil || stmt.GroupBy.Rollup || len(stmt.GroupBy.Items) != 1 ||
		stmt.Fields == nil || stmt.Distinct || stmt.Having != nil || stmt.OrderBy != nil ||
		stmt.Limit != nil || queryCalculatesFoundRows(query) || stmt.LockInfo != nil {
		return nil
	}
	if opts := stmt.SelectStmtOpts; opts != nil && (opts.SQLBigResult || opts.SQLSmallResult || opts.SQLBufferResult) {
		return nil
	}
	fields := query.Table.GroupFields.All()
	if len(fields) != 1 || fields[0].IsExpr {
		return nil
	}
	key := fields[0].Name()
	column := info.GetColumn(key)
	if column == nil || !isNumericCostType(column.DataType) {
		return nil
	}
	counts := 0
	for _, field := range stmt.Fields.Fields {
		if field == nil {
			return nil
		}
		switch expr := field.Expr.(type) {
		case *parser.AggregateFuncExpr:
			if !strings.EqualFold(expr.F, "count") || expr.Distinct || len(expr.Args) != 1 {
				return nil
			}
			arg, ok := expr.Args[0].(*parser.ValueExpr)
			if !ok || arg.IsNull() {
				return nil
			}
			counts++
		case *parser.ColumnNameExpr:
			if expr.Name == nil || !strings.EqualFold(expr.Name.Name.L, key) {
				return nil
			}
		default:
			return nil
		}
	}
	if counts != 1 {
		return nil
	}
	fixed := fixedOrderColumns(query.Table, info)
	return &groupedAccessWork{info: info, model: model, key: key, fixedKeys: fixed,
		keyRange: singleGroupKeyInterval(query.Table.GetWhereDNF(), key, fixed)}
}

// A conjunction of bounds on the grouping key and fixed equalities describes
// one interval after any fixed index prefix. IN lists and unions need separate
// ordering evidence for their individual traversals.
func singleGroupKeyInterval(dnf *explain.DNFResult, key string, fixed map[string]bool) bool {
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return false
	}
	conjunct := dnf.Conjuncts[0]
	hasBound := false
	for _, cond := range conjunct.OpConditions.Data() {
		switch {
		case cond == nil:
			return false
		case cond.Code == explain.OpConditionCodeRange && cond.ColumnL == key && cond.Value != nil:
			hasBound = true
		case cond.Code == explain.OpConditionCodeEq && fixed[cond.ColumnL]:
			continue
		default:
			return false
		}
	}
	return hasBound && conjunct.OtherConditions.Len() == 0
}

func (work *groupedAccessWork) cost(path *AccessPathEstimate, groups int64) (operatorCost float64, streaming bool) {
	if path.OutputRows == 0 {
		return 0, false
	}
	inputRows := float64(path.OutputRows)
	operatorCost = inputRows * (work.model.RowEvaluateCost + work.model.KeyCompareCost)
	streaming = work.suppliesGroup(path)
	if !streaming {
		operatorCost += work.model.MemoryTempTableCreateCost +
			(inputRows+float64(groups))*work.model.MemoryTempTableRowCost
	}
	return operatorCost, streaming
}

func (work *groupedAccessWork) suppliesGroup(path *AccessPathEstimate) bool {
	switch path.AccessMethod {
	case AccessMethodIndexScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodConstRow:
	case AccessMethodIndexRangeScan:
		if !work.keyRange {
			return false
		}
	default:
		return false
	}
	if len(path.UsedIndexes) != 1 {
		return false
	}
	// An index can have any direction for this single-key grouping.
	for _, key := range path.Properties.Ordering {
		if key.Column == work.key {
			return true
		}
		if !work.fixedKeys[key.Column] {
			return false
		}
	}
	return false
}

func (work *groupedAccessWork) selectPlan(query *LogicalQuery, paths []*AccessPathEstimate) (*AccessPathEstimate, *PlanNode) {
	groups := func(path *AccessPathEstimate) int64 {
		return estimateGroupedRows(query.Table, work.info, path.OutputRows)
	}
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
	return path, plan
}
