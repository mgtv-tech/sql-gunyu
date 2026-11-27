package cost

import (
	"context"
	"fmt"
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func (b *InternalWhatIfBackend) optimizeSetOperation(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || query.SetOp == nil || len(query.SetOp.Branches) < 2 || len(query.SetOp.Operators) != len(query.SetOp.Branches)-1 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"set operation branches are incomplete"}}, nil
	}
	branchPlans := make([]*QueryPlanEstimate, 0, len(query.SetOp.Branches))
	confidence := float64(1)
	var warnings []string
	for i, branch := range query.SetOp.Branches {
		plan, err := b.Optimize(ctx, branch, design, options)
		if err != nil {
			return nil, err
		}
		if plan == nil || !plan.Valid || plan.Root == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("set operation branch %d could not be optimized", i+1)}}, nil
		}
		branchPlans = append(branchPlans, plan)
		confidence = minFloat(confidence, plan.Confidence)
		warnings = append(warnings, plan.Warnings...)
	}
	root := branchPlans[0].Root
	for i, operator := range query.SetOp.Operators {
		root = b.combineSetPlansWithOptions(root, branchPlans[i+1].Root, operator, options)
	}
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: confidence, Warnings: uniqueCostStrings(warnings)}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) combineSetPlans(left, right *PlanNode, operator parser.SetOprType) *PlanNode {
	return b.combineSetPlansWithOptions(left, right, operator, DefaultGlobalOptimizeOptions())
}

func (b *InternalWhatIfBackend) combineSetPlansWithOptions(left, right *PlanNode, operator parser.SetOprType, options OptimizeOptions) *PlanNode {
	baseTotal := left.TotalCost + right.TotalCost
	rowsExamined := clampRows(float64(left.RowsExamined) + float64(right.RowsExamined))
	used := mergeIndexRefs(left.UsedIndexes, right.UsedIndexes)
	switch operator {
	case parser.UnionAll:
		outputRows := clampRows(float64(left.OutputRows) + float64(right.OutputRows))
		costRows := clampRows(float64(planCostRows(left)) + float64(planCostRows(right)))
		if options.WholeQueryCost {
			if left.OutputRows == 0 && right.OutputRows == 0 {
				outputRows = 0
			}
			costRows = outputRows
		}
		startup := left.StartupCost
		return &PlanNode{
			Operator: PlanAppend, Children: []*PlanNode{left, right},
			StartupCost: startup, RunCost: math.Max(baseTotal-startup, 0), TotalCost: baseTotal,
			OutputRows: outputRows, CostRows: costRows, RowsExamined: rowsExamined, UsedIndexes: used,
			Details: map[string]any{"set_operation": "UNION_ALL"}, Pipeline: left.Pipeline && right.Pipeline,
		}
	case parser.Union:
		if options.WholeQueryCost {
			model := NewCostContext(b.DBCtx).Cost
			inputRows := float64(left.OutputRows) + float64(right.OutputRows)
			// No joint projection NDV is available. Retain the existing overlap
			// fallback, label it, and charge all input rows for duplicate checks.
			rows := maxInt64(left.OutputRows, right.OutputRows)
			setCost := model.MemoryTempTableCreateCost + inputRows*model.KeyCompareCost + float64(rows)*model.MemoryTempTableRowCost
			total := baseTotal + setCost
			return &PlanNode{Operator: PlanUnionDistinct, Children: []*PlanNode{left, right},
				StartupCost: total, TotalCost: total, OutputRows: rows, CostRows: rows,
				Properties:   PhysicalProperties{Materialized: true},
				RowsExamined: rowsExamined, UsedIndexes: used, Pipeline: false,
				Details: map[string]any{"set_operation": "UNION_DISTINCT", "input_rows": inputRows,
					"operator_cost": setCost, "cardinality_assumption": "max_branch_rows_overlap_fallback",
					"storage_assumption": "in_memory_no_spill"}}
		}
		// The classic optimizer's statement cost sums each query block's
		// best_read (sql/sql_select.cc:accumulate_statement_cost). The UNION
		// result temporary table remains a blocking execution property, but its
		// runtime dedup work is not added to Last_query_cost.
		total := baseTotal
		return &PlanNode{
			Operator: PlanUnionDistinct, Children: []*PlanNode{left, right},
			StartupCost: total, TotalCost: total,
			OutputRows:   clampRows(math.Max(float64(left.OutputRows), float64(right.OutputRows))),
			CostRows:     clampRows(math.Max(float64(planCostRows(left)), float64(planCostRows(right)))),
			RowsExamined: rowsExamined, UsedIndexes: used,
			Details: map[string]any{"set_operation": "UNION_DISTINCT"}, Pipeline: false,
		}
	case parser.Intersect, parser.IntersectAll:
		model := NewCostContext(b.DBCtx).Cost
		setCost := float64(left.OutputRows+right.OutputRows) * model.KeyCompareCost
		total := baseTotal + setCost
		outputRows := math.Min(float64(left.OutputRows), float64(right.OutputRows))
		if operator == parser.Intersect {
			outputRows *= 0.5
		}
		return &PlanNode{
			Operator: PlanIntersect, Children: []*PlanNode{left, right},
			StartupCost: total, TotalCost: total, OutputRows: clampRows(outputRows),
			RowsExamined: rowsExamined, UsedIndexes: used,
			Details: map[string]any{"set_operation": fmt.Sprint(operator)}, Pipeline: false,
		}
	case parser.Except, parser.ExceptAll:
		model := NewCostContext(b.DBCtx).Cost
		setCost := float64(left.OutputRows+right.OutputRows) * model.KeyCompareCost
		total := baseTotal + setCost
		outputFraction := 0.5
		if operator == parser.ExceptAll {
			outputFraction = 0.75
		}
		return &PlanNode{
			Operator: PlanExcept, Children: []*PlanNode{left, right},
			StartupCost: total, TotalCost: total,
			OutputRows:   clampRows(float64(left.OutputRows) * outputFraction),
			RowsExamined: rowsExamined, UsedIndexes: used,
			Details: map[string]any{"set_operation": fmt.Sprint(operator)}, Pipeline: false,
		}
	default:
		return nil
	}
}
