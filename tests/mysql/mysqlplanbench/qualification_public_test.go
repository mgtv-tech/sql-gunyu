package main

import (
	"fmt"
	"regexp"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// Only simple indexes on this harness's owned tables may cross the mutation
// boundary. Generated SQL text is never trusted or executed here.
func qualificationApprovedIndexes(report *analysis.AnalyzeResult, schema string) ([]benchIndex, error) {
	if report == nil {
		return nil, fmt.Errorf("public report is absent")
	}
	tables := map[string]string{}
	allowed := map[string]map[string]bool{
		qualificationOrders: {"id": true, "user_id": true, "status": true, "serial_no": true, "amount": true, "note": true},
		qualificationItems:  {"id": true, "sku_id": true, "price": true, "qty": true},
	}
	for _, table := range report.Tables {
		if table.Identity.Schema == schema && allowed[table.Identity.Name] != nil {
			tables[table.ID] = table.Identity.Name
		}
	}
	var indexes []benchIndex
	seen := map[string]bool{}
	for _, recommendation := range report.Recommendations {
		for _, action := range recommendation.Actions {
			index := action.Definition.Index
			table := tables[action.Target.TableID]
			if action.Kind != "INDEX" || action.Execution.Availability != "AVAILABLE" || table == "" || index == nil || index.Method != "BTREE" || len(index.Keys) == 0 || len(index.Include) > 0 || index.PredicateStatus != "NOT_APPLICABLE" || (index.Unique != nil && *index.Unique) || (index.Primary != nil && *index.Primary) || !regexp.MustCompile("^idx_p3d_[a-z0-9_]+$").MatchString(index.Name) {
				return nil, fmt.Errorf("recommendation is outside the owned simple-index scope")
			}
			candidate := benchIndex{Table: table, Name: index.Name}
			for _, key := range index.Keys {
				if !allowed[table][key.Column] || key.ExpressionStatus != "" || key.PrefixLength != nil || key.Direction != "ASC" {
					return nil, fmt.Errorf("unsupported recommended index key")
				}
				candidate.Columns = append(candidate.Columns, key.Column)
			}
			identity := table + "." + index.Name
			if seen[identity] {
				return nil, fmt.Errorf("duplicate recommended index identity")
			}
			seen[identity] = true
			indexes = append(indexes, candidate)
		}
	}
	if len(indexes) == 0 || len(indexes) > 4 {
		return nil, fmt.Errorf("empty or unbounded recommendation design")
	}
	return indexes, nil
}
