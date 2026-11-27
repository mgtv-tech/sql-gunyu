package cost

import (
	"slices"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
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
	items *explain.VirtualFieldSet, tableInfos TableInfoMap) []*db.VirtualIndex {
	if table == nil || items == nil || items.Len() == 0 {
		return nil
	}

	dnf := table.GetWhereDNF()
	var eqCols map[string]bool
	if dnf != nil {
		if len(dnf.Conjuncts) > 1 {
			return nil
		}
		if !dnf.Overflow && len(dnf.Conjuncts) == 1 && dnf.Conjuncts[0] != nil {
			info := tableInfos.GetTableInfoFor(table)
			if info != nil {
				eqCols = fixedOrderColumns(table, info)
			} else {
				for _, cond := range dnf.Conjuncts[0].GetEqConds() {
					if cond != nil && cond.Value != nil {
						if eqCols == nil {
							eqCols = make(map[string]bool)
						}
						eqCols[cond.ColumnL] = true
					}
				}
			}
		}
	}

	fields := items.All()
	isOrderItems := false
	for _, field := range fields {
		if field != nil && (field.FieldType == explain.VFieldOrder || field.FieldType == explain.VFieldOrderDesc) {
			isOrderItems = true
			break
		}
	}

	matchedIndexes := []*db.VirtualIndex{}
	for _, idx := range vindexes {
		if idx == nil || len(idx.ColumnsL) == 0 || idx.PartOrder(0).Unordered {
			continue
		}
		match := true
		j := 0
		var reverse, haveDirection, reqHasAsc, reqHasDesc, missingDirection bool
		for i := 0; i < len(fields); {
			field := fields[i]
			if field == nil || field.IsExpr || field.Name() == "" {
				match = false
				break
			}
			if isOrderItems && eqCols[field.Name()] {
				i++
				continue
			}
			if j >= len(idx.ColumnsL) {
				match = false
				break
			}
			part := idx.PartOrder(j)
			if part.Expression || part.Unordered || (part.WidthKnown && !part.FullWidth) {
				match = false
				break
			}
			if field.Name() != idx.ColumnsL[j] {
				if eqCols[idx.ColumnsL[j]] {
					j++
					continue
				}
				match = false
				break
			}
			if isOrderItems {
				reqDir := "ASC"
				if field.FieldType == explain.VFieldOrderDesc {
					reqDir = "DESC"
					reqHasDesc = true
				} else {
					reqHasAsc = true
				}
				if part.Direction != "" {
					flip := part.Direction != reqDir
					if haveDirection && flip != reverse {
						match = false
						break
					}
					reverse, haveDirection = flip, true
				} else {
					missingDirection = true
					if reqHasAsc && reqHasDesc {
						match = false
						break
					}
				}
			}
			i++
			j++
		}
		if match && isOrderItems && missingDirection && reqHasAsc && reqHasDesc {
			match = false
		}
		if match {
			matchedIndexes = append(matchedIndexes, idx)
		}
	}
	return matchedIndexes
}

type orderSupport uint8

const missingIndexOrderEvidence = "whole-query ORDER BY comparison requires existing index key directions or prefix lengths and an ordered access method"

const (
	orderUnsupported orderSupport = iota
	orderSupported
	orderUnknown
)

// An unknown proof retains the requested keys only for the optimistic
// lower-bound comparison. Only confirmed evidence may enter a plan.
type orderProof struct {
	keys    []OrderKey
	support orderSupport
	scan    string
}

func (p orderProof) confirmed() ([]OrderKey, orderSupport) {
	if p.support == orderSupported {
		return p.keys, p.support
	}
	return nil, p.support
}

func singleTableOrder(path *AccessPathEstimate, table *explain.VirtualTable, info *db.TableInfo,
	design *PhysicalDesign, constraints *PlanConstraints) ([]OrderKey, orderSupport) {
	return singleTableOrderProof(path, table, info, design, constraints).confirmed()
}

func singleTableOrderProof(path *AccessPathEstimate, table *explain.VirtualTable, info *db.TableInfo,
	design *PhysicalDesign, constraints *PlanConstraints) orderProof {
	if len(path.indexes) != 1 || len(path.UsedIndexes) != 1 {
		return orderProof{}
	}
	switch path.AccessMethod {
	case AccessMethodIndexRangeScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexScan, AccessMethodConstRow:
	default:
		return orderProof{}
	}
	return indexOrderProof(path.indexes[0], table, info, design, constraints, fixedOrderColumns(table, info), path.AccessMethod)
}

func indexOrderProof(index *db.VirtualIndex, table *explain.VirtualTable, info *db.TableInfo,
	design *PhysicalDesign, constraints *PlanConstraints, constants map[string]bool, access AccessMethod) orderProof {
	if index == nil || len(index.ColumnsL) == 0 || info == nil || info.Meta == nil ||
		constraints != nil && len(constraints.IndexHints) > 0 &&
			!indexAllowedForScope(design, table, IndexScopeOrderBy, constraints, index.Name) {
		return orderProof{}
	}
	innodb := strings.EqualFold(info.Meta.Engine, "InnoDB")
	first := index.PartOrder(0)
	// InnoDB ordinary scalar keys containing a numeric/temporal field cannot
	// be FULLTEXT or SPATIAL. MEMORY also supports HASH on the same fields.
	knownMethod := !index.Exist || first.MethodKnown || first.Direction != "" || innodb && (index.IsPrimary ||
		slices.ContainsFunc(index.ColumnsL, func(name string) bool { return info.GetColumn(name).IndexKeyAlwaysFullWidth() }))
	key := index
	nextKey := 0
	proof := orderProof{support: orderSupported}
	var reverse, haveDirection, mixed, missingDirection, unknownReverseRange bool
	varying := 0
	for _, field := range table.OrderFields.All() {
		name := field.Name()
		if name == "" || field.IsExpr {
			return orderProof{}
		}
		direction := "ASC"
		if field.FieldType == explain.VFieldOrderDesc {
			direction = "DESC"
		}
		proof.keys = append(proof.keys, OrderKey{Table: table.GetRealNameL(), Column: name, Direction: direction})
		if constants[name] {
			continue
		}
		for {
			for nextKey < len(key.ColumnsL) {
				col := key.ColumnsL[nextKey]
				if constants[col] {
					part := key.PartOrder(nextKey)
					if first.Unordered || part.Unordered || (part.WidthKnown && !part.FullWidth) {
						return orderProof{}
					}
					if !knownMethod {
						proof.support = orderUnknown
					}
					nextKey++
					continue
				}
				if key != index {
					if pos := slices.Index(index.ColumnsL, col); pos >= 0 && info.IndexPartCoversValue(index, pos) {
						nextKey++
						continue
					}
				}
				break
			}
			if nextKey < len(key.ColumnsL) {
				break
			}
			if key != index || index.IsPrimary || !innodb || info.Stats == nil || !info.Stats.OptimizerSwitches.UsesIndexExtensions() {
				return orderProof{}
			}
			// InnoDB appends the missing clustered key parts in the order and
			// direction of the declared PRIMARY key, even for a simulated index.
			key = clusteredOrderIndex(design, table, info)
			if key == nil {
				return orderProof{}
			}
			nextKey = 0
		}
		// test_if_order_by_key rejects sorting by a later declared key
		// part of a prefix index on a partitioned table, even if the
		// partition pruning proof selects just one partition.
		if key == index && nextKey > 0 && len(info.Meta.Partitions) > 0 {
			for i := range key.ColumnsL {
				if !info.IndexPartCoversValue(key, i) {
					if key.PartOrder(i).WidthKnown {
						return orderProof{}
					}
					proof.support = orderUnknown
				}
			}
		}
		if key.ColumnsL[nextKey] != name {
			return orderProof{}
		}
		part := key.PartOrder(nextKey)
		nextKey++
		if first.Unordered || part.Unordered || part.WidthKnown && !part.FullWidth {
			return orderProof{}
		}
		if !knownMethod || !part.WidthKnown && !info.GetColumn(name).IndexKeyAlwaysFullWidth() {
			proof.support = orderUnknown
		}
		varying++
		if part.Direction == "" {
			missingDirection = true
			unknownReverseRange = key != index || nextKey > 1
			continue
		}
		mixed = mixed || first.Direction != "" && part.Direction != first.Direction
		flip := part.Direction != direction
		if haveDirection && flip != reverse {
			return orderProof{}
		}
		reverse, haveDirection = flip, true
	}
	if len(proof.keys) == 0 {
		return orderProof{}
	}
	if varying > 1 && missingDirection || access == AccessMethodIndexRangeScan && unknownReverseRange {
		proof.support = orderUnknown
	}
	if haveDirection {
		proof.scan = "FORWARD"
		if reverse {
			proof.scan = "BACKWARD"
			if access == AccessMethodIndexRangeScan {
				// test_if_order_by_key disallows reverse quick scans on mixed
				// ASC/DESC parts. Ref and full index scans remain alternatives.
				if mixed {
					return orderProof{}
				}
				if first.Direction == "" {
					proof.support = orderUnknown
				}
			}
		}
	}
	return proof
}

// The actual clustered key must exist in the design being priced. Its
// catalog evidence is included in that design's private plan-cache identity.
func clusteredOrderIndex(design *PhysicalDesign, table *explain.VirtualTable, info *db.TableInfo) *db.VirtualIndex {
	if design == nil {
		return info.PrimaryIndex()
	}
	_, td := design.tableDesign(physicalRelationKey(table))
	if td != nil && !td.RemovedIndexes["primary"] {
		for _, index := range td.ExistingIndexes {
			if index != nil && index.IsPrimary {
				return index
			}
		}
	}
	return nil
}
