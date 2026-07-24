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
