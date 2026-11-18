package cost

import (
	"reflect"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// joinAccessOrdering records occurrence-local order only for hypothetical
// ascending indexes. Existing metadata does not describe key directions.
func joinAccessOrdering(table *LogicalTable, path *AccessPathEstimate, info *db.TableInfo) []OrderKey {
	if table == nil || table.Node == nil || len(path.UsedIndexes) != 1 {
		return nil
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
		return nil
	}
	knownAscending := false
	for _, index := range path.indexes {
		if index != nil && index.Name == path.UsedIndexes[0].Name && !index.Exist {
			knownAscending = true
		}
	}
	if !knownAscending {
		return nil
	}
	constants := fixedOrderColumns(table.Node, info)
	var ordering []OrderKey
	for _, key := range path.Properties.Ordering {
		if !constants[key.Column] {
			key.Table = VirtualRelationKey(table.Node)
			ordering = append(ordering, key)
		}
	}
	return ordering
}

func fixedOrderColumns(table *explain.VirtualTable, info *db.TableInfo) map[string]bool {
	var constants map[string]bool
	if dnf := table.GetWhereDNF(); dnf != nil && !dnf.Overflow && len(dnf.Conjuncts) == 1 && dnf.Conjuncts[0] != nil {
		for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
			if condition == nil {
				continue
			}
			var column string
			var value any
			switch expr := condition.Expr.(type) {
			case *parser.BinaryOperationExpr:
				if expr.Op == parser.OpEQ {
					column, value, _ = extractColumnAndValue(expr)
				}
			case *parser.PatternInExpr:
				if !expr.Not && expr.Sel == nil {
					for _, item := range expr.List {
						if isNullValue(item) {
							continue
						}
						literal := extractValueFromExpr(item)
						if literal == nil || (value != nil && !reflect.DeepEqual(value, literal)) {
							value = nil
							break
						}
						value = literal
					}
					column = condition.ColumnL
				}
			}
			if column != "" && fixedOrderKeyValue(info, column, value) {
				if constants == nil {
					constants = make(map[string]bool)
				}
				constants[column] = true
			}
		}
	}
	return constants
}

// Cross-type equality can match multiple distinct keys (for example a string
// column compared numerically), so it cannot establish a fixed order prefix.
func fixedOrderKeyValue(info *db.TableInfo, name string, value any) bool {
	column := info.GetColumn(name)
	if column == nil {
		return false
	}
	switch value.(type) {
	case string:
		return isStringCostType(column.DataType)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return isNumericCostType(column.DataType)
	default:
		return false
	}
}

func sameJoinOrdering(left, right []OrderKey) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// orderedJoinPlan proves that one driver provides the complete ORDER BY.
// Expressions, mixed forward/backward scans and ambiguous occurrences fall
// back to sorting. Reversing a scan never mutates a memo or cached plan.
func orderedJoinPlan(query *LogicalQuery, root *PlanNode, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, bool) {
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 || root == nil || len(root.Properties.Ordering) < len(stmt.OrderBy.Items) {
		return root, false
	}
	names := map[string][]int{}
	for _, table := range query.Tables {
		names[table.Alias] = append(names[table.Alias], table.ID)
		if table.RealName != table.Alias {
			names[table.RealName] = append(names[table.RealName], table.ID)
		}
	}
	driver := root
	for driver.Operator == PlanNestedLoopJoin || driver.Operator == PlanFirstMatch {
		if len(driver.Children) != 2 {
			return root, false
		}
		driver = driver.Children[0]
	}
	if driver.Operator != PlanIndexScan || len(driver.UsedIndexes) != 1 {
		return root, false
	}
	reverse := false
	for i, item := range stmt.OrderBy.Items {
		column, ok := item.Expr.(*parser.ColumnNameExpr)
		if !ok {
			return root, false
		}
		ref, err := resolveLogicalColumn(column.Name, names)
		if err != nil || ref.TableID < 0 || ref.TableID >= len(query.Tables) {
			return root, false
		}
		table := query.Tables[ref.TableID]
		key := root.Properties.Ordering[i]
		if key.Table != VirtualRelationKey(table.Node) || key.Column != ref.Column ||
			!indexAllowedForScope(design, table.Node, IndexScopeOrderBy, options.PlanConstraints, driver.UsedIndexes[0].Name) {
			return root, false
		}
		flip := item.Desc != (key.Direction == "DESC")
		if i > 0 && flip != reverse {
			return root, false
		}
		reverse = flip
	}
	if !reverse {
		return root, true
	}
	result := clonePlanNode(root)
	for node := result; ; node = node.Children[0] {
		for i := range node.Properties.Ordering {
			if node.Properties.Ordering[i].Direction == "DESC" {
				node.Properties.Ordering[i].Direction = "ASC"
			} else {
				node.Properties.Ordering[i].Direction = "DESC"
			}
		}
		if node.Operator == PlanIndexScan {
			direction := "BACKWARD"
			if node.Details["scan_direction"] == direction {
				direction = "FORWARD"
			}
			node.Details["scan_direction"] = direction
			break
		}
	}
	return result, true
}

func removeSatisfiedJoinSort(query *LogicalQuery, root *PlanNode, operators []*PlanNode, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, []*PlanNode) {
	if len(query.Tables) < 2 {
		return root, operators
	}
	// A WHERE subquery may destroy the outer order (for example a hash semi
	// join), so check the completed filter plan rather than the original outer.
	for i, operator := range operators {
		if operator.Operator != PlanSort || i != len(operators)-1 {
			continue
		}
		if ordered, ok := orderedJoinPlan(query, root, design, options); ok {
			return ordered, operators[:i]
		}
	}
	return root, operators
}
