package optimizer

import (
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// missingPredicateColumns uses diagnosed conditions, never candidate key order
// or covering columns, to describe the access gap.
func missingPredicateColumns(table *explain.VirtualTable, conjuncts []*explain.Conjunct) []string {
	seen := map[string]bool{}
	for _, conjunct := range conjuncts {
		if conjunct == nil || conjunct.OpConditions == nil {
			continue
		}
		for _, condition := range conjunct.OpConditions.Data() {
			if condition == nil || condition.ColumnL == "" {
				continue
			}
			if condition.RealTableL != "" && !strings.EqualFold(condition.RealTableL, table.GetRealNameL()) {
				continue
			}
			if condition.SchemaL != "" && table.Schema.L != "" && !strings.EqualFold(condition.SchemaL, table.Schema.L) {
				continue
			}
			seen[condition.ColumnL] = true
		}
	}
	columns := make([]string, 0, len(seen))
	for column := range seen {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	return columns
}
