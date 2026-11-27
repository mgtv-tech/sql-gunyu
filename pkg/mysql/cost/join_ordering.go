package cost

import (
	"reflect"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// joinAccessOrdering records occurrence-local physical order only for proven
// ordered B-tree index scans (excluding HASH/FULLTEXT/SPATIAL, prefix parts,
// functional expressions, unknown directions, and multi-partition scans).
// The second result reports whether the matched key parts mix ASC and DESC;
// the third returns sorted constant-filtered columns on the driver table that
// can be skipped when matching ORDER BY items.
func joinAccessOrdering(table *LogicalTable, path *AccessPathEstimate, info *db.TableInfo, pruning partitionPruningResult) ([]OrderKey, bool, []string) {
	if table == nil || table.Node == nil || path == nil || len(path.UsedIndexes) != 1 {
		return nil, false, nil
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
		return nil, false, nil
	}
	if len(pruning.Selected) > 1 || (info != nil && info.Meta != nil && len(info.Meta.Partitions) > 1 && len(pruning.Selected) == 0) {
		return nil, false, nil
	}
	var selectedIndex *db.VirtualIndex
	for _, index := range path.indexes {
		if index != nil && index.Name == path.UsedIndexes[0].Name {
			selectedIndex = index
			break
		}
	}
	if selectedIndex == nil || len(selectedIndex.ColumnsL) == 0 {
		return nil, false, nil
	}
	innodb := info != nil && info.Meta != nil && strings.EqualFold(info.Meta.Engine, "InnoDB")
	first := selectedIndex.PartOrder(0)
	if first.Unordered {
		return nil, false, nil
	}
	knownOrderedMethod := !selectedIndex.Exist || (first.MethodKnown && !first.Unordered) || first.Direction != "" || (innodb && selectedIndex.IsPrimary)
	if !knownOrderedMethod {
		return nil, false, nil
	}
	partitioned := info != nil && info.Meta != nil && len(info.Meta.Partitions) > 0
	partitionHasPrefix := false
	if partitioned {
		for i := range selectedIndex.ColumnsL {
			if !info.IndexPartCoversValue(selectedIndex, i) {
				partitionHasPrefix = true
				break
			}
		}
	}
	constants := fixedOrderColumns(table.Node, info)
	var fixedCols []string
	if len(constants) > 0 {
		fixedCols = make([]string, 0, len(constants))
		for col := range constants {
			fixedCols = append(fixedCols, col)
		}
		sort.Strings(fixedCols)
	}
	relationKey := VirtualRelationKey(table.Node)
	var ordering []OrderKey
	var firstDir string
	mixed := false
	for i, col := range selectedIndex.ColumnsL {
		if i > 0 && partitionHasPrefix {
			break
		}
		part := selectedIndex.PartOrder(i)
		if part.Unordered || part.Expression {
			break
		}
		if info != nil {
			if !info.IndexPartCoversValue(selectedIndex, i) {
				break
			}
		} else if part.WidthKnown && !part.FullWidth {
			break
		}
		dir := part.Direction
		if dir == "" && innodb && selectedIndex.IsPrimary && len(selectedIndex.ColumnsL) == 1 {
			dir = "ASC"
		}
		if dir != "" {
			if firstDir == "" {
				firstDir = dir
			} else if dir != firstDir {
				mixed = true
			}
		}
		if constants[col] {
			continue
		}
		if dir == "" {
			break
		}
		ordering = append(ordering, OrderKey{Table: relationKey, Column: col, Direction: dir})
	}
	return ordering, mixed, fixedCols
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
	if info == nil {
		return false
	}
	dataType := ""
	if column := info.GetColumn(name); column != nil {
		dataType = column.DataType
	} else if colStats := info.GetColumnStats(name); colStats != nil {
		dataType = colStats.DataType
	}
	if dataType == "" {
		return false
	}
	switch value.(type) {
	case string:
		return isStringCostType(dataType)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return isNumericCostType(dataType)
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
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 || root == nil {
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
	for driver.Operator == PlanNestedLoopJoin || driver.Operator == PlanFirstMatch ||
		((driver.Operator == PlanLeftOuterJoin || driver.Operator == PlanRightOuterJoin) &&
			driver.Details["algorithm"] == "NESTED_LOOP") {
		if len(driver.Children) != 2 {
			return root, false
		}
		driver = driver.Children[0]
	}
	if driver.Operator != PlanIndexScan || len(driver.UsedIndexes) != 1 {
		return root, false
	}
	fixedCols := driverFixedOrderColumns(driver)
	if len(root.Properties.Ordering) == 0 && len(fixedCols) == 0 {
		return root, false
	}
	reverse := false
	haveDirection := false
	ordIdx := 0
	for _, item := range stmt.OrderBy.Items {
		column, ok := item.Expr.(*parser.ColumnNameExpr)
		if !ok {
			return root, false
		}
		ref, err := resolveLogicalColumn(column.Name, names)
		if err != nil || ref.TableID < 0 || ref.TableID >= len(query.Tables) {
			return root, false
		}
		table := query.Tables[ref.TableID]
		if fixedCols[ref.Column] && driverMatchesLogicalTable(driver, table) {
			if !indexAllowedForScope(design, table.Node, IndexScopeOrderBy, options.PlanConstraints, driver.UsedIndexes[0].Name) {
				return root, false
			}
			continue
		}
		if ordIdx >= len(root.Properties.Ordering) {
			return root, false
		}
		key := root.Properties.Ordering[ordIdx]
		if key.Table != VirtualRelationKey(table.Node) || key.Column != ref.Column || key.Direction == "" ||
			!indexAllowedForScope(design, table.Node, IndexScopeOrderBy, options.PlanConstraints, driver.UsedIndexes[0].Name) {
			return root, false
		}
		flip := item.Desc != (key.Direction == "DESC")
		if haveDirection && flip != reverse {
			return root, false
		}
		reverse = flip
		haveDirection = true
		ordIdx++
	}
	if !reverse {
		return root, true
	}
	if driver.Details["access_method"] == string(AccessMethodIndexRangeScan) && driverHasMixedOrderDirections(driver) {
		// MySQL test_if_order_by_key disallows reverse quick range scans on
		// indexes with mixed ASC/DESC key parts.
		return root, false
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

func driverFixedOrderColumns(driver *PlanNode) map[string]bool {
	if driver == nil || driver.Details == nil {
		return nil
	}
	raw, ok := driver.Details["fixed_order_columns"]
	if !ok || raw == nil {
		return nil
	}
	switch cols := raw.(type) {
	case []string:
		if len(cols) == 0 {
			return nil
		}
		out := make(map[string]bool, len(cols))
		for _, c := range cols {
			out[c] = true
		}
		return out
	case []any:
		if len(cols) == 0 {
			return nil
		}
		out := make(map[string]bool, len(cols))
		for _, item := range cols {
			if s, ok := item.(string); ok {
				out[s] = true
			}
		}
		return out
	default:
		return nil
	}
}

func driverMatchesLogicalTable(driver *PlanNode, table *LogicalTable) bool {
	if driver == nil || table == nil || table.Node == nil {
		return false
	}
	if qbID, ok := planDetailInt64(driver.Details, "query_block_id"); ok {
		if qbID != int64(table.Node.QueryBlockID) {
			return false
		}
	}
	return driver.Details["alias"] == table.Alias && driver.Details["table"] == table.RealName
}

func driverHasMixedOrderDirections(driver *PlanNode) bool {
	if driver == nil {
		return false
	}
	if mixed, _ := driver.Details["mixed_order_directions"].(bool); mixed {
		return true
	}
	var first string
	for _, key := range driver.Properties.Ordering {
		if key.Direction == "" {
			continue
		}
		if first == "" {
			first = key.Direction
		} else if key.Direction != first {
			return true
		}
	}
	return false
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

// An ordered source only meets an ORDER BY whose bound occurrence, prefix
// and directions it actually produces. Ordinary outer scans carry the
// physical table name; a projected join order uses an occurrence-specific key.
func (b *InternalWhatIfBackend) nestedPlanProvidesOrder(query *LogicalQuery, root *PlanNode) bool {
	if query == nil || len(query.Tables) != 1 || root == nil {
		return false
	}
	table := query.Tables[0]
	if table == nil || table.Node == nil {
		return false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.OrderBy == nil || len(stmt.OrderBy.Items) == 0 {
		return false
	}
	source := root
	for len(source.Children) > 0 && source.Children[0] != nil {
		source = source.Children[0]
	}
	outerScan := source.Details["query_block_id"] == table.Node.QueryBlockID && source.Details["table"] == table.RealName
	occurrence := VirtualRelationKey(table.Node)
	isOuterKey := func(key OrderKey) bool {
		return key.Table == occurrence || (outerScan && key.Table == table.Node.GetRealNameL())
	}
	var fixed map[string]bool
	info := b.tableInfoForLogical(table)
	if info != nil {
		fixed = fixedOrderColumns(table.Node, info)
	}
	at := 0
	provided := root.Properties.Ordering
	for i, item := range stmt.OrderBy.Items {
		col, ok := item.Expr.(*parser.ColumnNameExpr)
		if !ok || !existenceColumnBelongsTo(col.Name, table) {
			return false
		}
		if fixed[col.Name.Name.L] {
			continue
		}
		for at < len(provided) && isOuterKey(provided[at]) && fixed[provided[at].Column] {
			at++
		}
		if at == len(provided) {
			return false
		}
		key := provided[at]
		if !isOuterKey(key) || key.Column != col.Name.Name.L ||
			(item.Desc && key.Direction != "DESC") || (!item.Desc && key.Direction != "ASC") {
			return false
		}
		// An ordered non-null unique outer key resolves all remaining ties.
		if i+1 < len(stmt.OrderBy.Items) && info != nil && censusUniqueKey(info, []string{key.Column}) {
			return true
		}
		at++
	}
	return true
}
