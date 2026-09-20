package cost

import (
	"strings"
)

func (b *InternalWhatIfBackend) applyWindowOperators(query *LogicalQuery, root *PlanNode,
	design *PhysicalDesign) *PlanNode {
	return b.applyWindowOperatorsWithOptions(query, root, design, DefaultGlobalOptimizeOptions())
}

func (b *InternalWhatIfBackend) applyWindowOperatorsWithOptions(query *LogicalQuery, root *PlanNode,
	design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if query == nil || root == nil || len(query.Windows) == 0 {
		return root
	}
	seenOrdering := make(map[string]bool)
	for _, window := range query.Windows {
		keys := append(append([]string(nil), window.PartitionColumns...), window.OrderColumns...)
		signature := strings.Join(keys, ",")
		sortCost := float64(0)
		if signature != "" && !seenOrdering[signature] &&
			!windowOrderingSatisfied(query, root, design, keys, options.PlanConstraints) {
			// Window::compute_cost adds prefix_rowcount once per window that
			// requires sorting.
			sortCost = float64(planCostRows(root))
		}
		seenOrdering[signature] = true
		windowCost := sortCost
		// Classic EXPLAIN exposes the window sort as sort_cost. It does not
		// add a second row-evaluation charge merely because a ROWS/RANGE frame
		// is present; frame execution belongs to runtime, not query_cost.
		root = wrapPlanNode(root, PlanWindow, windowCost, root.OutputRows, true)
		root.Details = map[string]any{
			"partition_columns": window.PartitionColumns,
			"order_columns":     window.OrderColumns,
			"sort_reused":       sortCost == 0,
			"has_frame":         window.HasFrame,
		}
	}
	return root
}

func windowOrderingSatisfied(query *LogicalQuery, root *PlanNode, design *PhysicalDesign, keys []string,
	constraints *PlanConstraints) bool {
	if len(keys) == 0 || query == nil || len(query.Tables) != 1 || len(root.UsedIndexes) == 0 {
		return len(keys) == 0
	}
	table := query.Tables[0]
	tableKey := logicalRelationKey(table)
	for _, used := range root.UsedIndexes {
		if used.Relation.Table != "" {
			if used.Relation != tableKey {
				continue
			}
		} else if !strings.EqualFold(used.Table, table.RealName) {
			continue
		}
		if !indexAllowedForScope(design, table.Node, IndexScopeOrderBy, constraints, used.Name) {
			continue
		}
		for _, index := range design.AvailableIndexes(tableKey) {
			if index == nil || !strings.EqualFold(index.Name, used.Name) || len(index.ColumnsL) < len(keys) {
				continue
			}
			matched := true
			for i, key := range keys {
				if !strings.EqualFold(index.ColumnsL[i], key) {
					matched = false
					break
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}
