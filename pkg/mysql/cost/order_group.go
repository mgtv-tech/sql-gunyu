package cost

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

type tableColumn struct {
	TableL  string
	TableO  string
	ColumnO string
	ColumnL string
}

func (ci *tableColumn) matchTable(tableName string) bool {
	return ci.TableL == tableName || ci.TableO == tableName
}

func indexCanOptimizeOrderGroup(vindexes []*db.VirtualIndex, table *explain.VirtualTable,
	items *explain.VirtualFieldSet, _ TableInfoMap) []*db.VirtualIndex {

	dnf := table.GetWhereDNF()
	eqCols := collections.NewSet[string]()

	if dnf != nil {
		if len(dnf.Conjuncts) > 1 {
			return nil
		}
		cnf := dnf.Conjuncts[0]
		for _, cond := range cnf.GetEqConds() {
			eqCols.Add(cond.ColumnL)
		}
	}

	matchedIndexes := []*db.VirtualIndex{}
	fields := items.All()
	for _, idx := range vindexes {
		match := true
		j := 0
		for i := 0; i < len(fields); {
			if j >= len(idx.ColumnsL) {
				match = false
				break
			}
			if fields[i].Name() != idx.ColumnsL[j] {
				if eqCols.Contains(idx.ColumnsL[j]) {
					j++
					continue
				}
				match = false
				break
			}
			i++
			j++
		}
		if match {
			matchedIndexes = append(matchedIndexes, idx)
		}
	}
	return matchedIndexes
}

type orderSupport uint8

const (
	orderUnsupported orderSupport = iota
	orderSupported
	orderUnknown
)

// singleTableOrder checks that one index traversal supplies the entire ORDER
// BY, independently of LIMIT. Unknown metadata must not count as sort work
// saved by a hypothetical index. Only fixed equality keys can be skipped.
func singleTableOrder(path *AccessPathEstimate, table *explain.VirtualTable, info *db.TableInfo,
	design *PhysicalDesign, constraints *PlanConstraints) ([]OrderKey, orderSupport) {
	if len(path.indexes) != 1 || len(path.UsedIndexes) != 1 {
		return nil, orderUnsupported
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
		return nil, orderUnsupported
	}
	index := path.indexes[0]
	return indexOrder(index, table, info, design, constraints, fixedOrderColumns(table, info))
}

func indexOrder(index *db.VirtualIndex, table *explain.VirtualTable, info *db.TableInfo,
	design *PhysicalDesign, constraints *PlanConstraints, constants map[string]bool) ([]OrderKey, orderSupport) {
	if constraints != nil && len(constraints.IndexHints) > 0 &&
		!indexAllowedForScope(design, table, IndexScopeOrderBy, constraints, index.Name) {
		return nil, orderUnsupported
	}

	fields := table.OrderFields.All()
	var ordering []OrderKey
	var scanDirection string
	unknown := false
	nextKey := 0
	for _, field := range fields {
		name := field.Name()
		if name == "" || field.IsExpr {
			return nil, orderUnsupported
		}
		if !constants[name] {
			for nextKey < len(index.ColumnsL) && constants[index.ColumnsL[nextKey]] {
				nextKey++
			}
			if nextKey == len(index.ColumnsL) || index.ColumnsL[nextKey] != name {
				return nil, orderUnsupported
			}
			nextKey++
		}
		direction := "ASC"
		if field.FieldType == explain.VFieldOrderDesc {
			direction = "DESC"
		}
		if !constants[name] {
			// Hypothetical keys are ascending. Existing index metadata has
			// neither key directions nor prefix lengths, so only one varying
			// key whose type cannot use a prefix index can prove order.
			if index.Exist && (scanDirection != "" || !existingIndexCanProveOrder(info.GetColumn(name))) {
				unknown = true
			}
			if !index.Exist && scanDirection != "" && scanDirection != direction {
				return nil, orderUnsupported
			}
			scanDirection = direction
		}
		ordering = append(ordering, OrderKey{Table: table.GetRealNameL(), Column: name, Direction: direction})
	}
	// Complete key matching first: missing keys prove that a sort is needed
	// even when direction or prefix metadata for an earlier key is absent.
	if unknown {
		return nil, orderUnknown
	}
	if len(ordering) == 0 {
		return nil, orderUnsupported
	}
	return ordering, orderSupported
}

func existingIndexCanProveOrder(column *db.TableColumnMeta) bool {
	if column == nil {
		return false
	}
	switch column.DataType {
	case "date", "datetime", "time", "timestamp", "year":
		return true
	default:
		return isNumericCostType(column.DataType)
	}
}
