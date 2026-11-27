package cost

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type partitionPruningResult struct {
	Pruned   bool
	Explicit bool
	Selected []string
	Total    int
	Rows     int64
	Pages    int64
	Warning  string
}

// scopeTableInfoForPartitions creates a shallow statistics view for the
// partitions reachable by this table reference. It never mutates the cached
// TableInfo. Complex partition expressions deliberately fall back to the full
// table rather than pretending that pruning is exact.
func scopeTableInfoForPartitions(table *explain.VirtualTable, info *db.TableInfo) (*db.TableInfo, partitionPruningResult, error) {
	if table == nil || info == nil || info.Meta == nil {
		return info, partitionPruningResult{}, nil
	}
	partitions := info.Meta.Partitions
	explicit := table.TableName != nil && len(table.TableName.PartitionNames) > 0
	if len(partitions) == 0 {
		if explicit {
			return nil, partitionPruningResult{}, fmt.Errorf("explicit partition selection requires partition metadata")
		}
		return info, partitionPruningResult{}, nil
	}

	selected, warning, err := selectTablePartitions(table, partitions)
	if err != nil {
		return nil, partitionPruningResult{}, err
	}
	if len(selected) == 0 {
		return nil, partitionPruningResult{}, fmt.Errorf("partition pruning selected no known partition")
	}
	if len(selected) == len(partitions) {
		return info, partitionPruningResult{Explicit: explicit, Selected: partitionNames(selected), Total: len(partitions), Warning: warning}, nil
	}

	var selectedRows, totalRows int64
	for _, partition := range partitions {
		totalRows += maxInt64(partition.Rows, 0)
	}
	for _, partition := range selected {
		selectedRows += maxInt64(partition.Rows, 0)
	}
	if totalRows <= 0 {
		return nil, partitionPruningResult{}, fmt.Errorf("partition row estimates are unavailable")
	}
	// The legacy access-cost model assumes a positive relation cardinality.
	// Preserve that invariant even for an estimated-empty partition.
	scopedRows := maxInt64(selectedRows, 1)
	totalPages := info.GetTotalPages()
	scopedPages := int64(math.Ceil(float64(maxInt64(totalPages, 1)) * float64(scopedRows) / float64(totalRows)))
	scopedPages = maxInt64(scopedPages, 1)

	metaCopy := *info.Meta
	metaCopy.Rows = scopedRows
	if info.Meta.DataLength > 0 {
		metaCopy.DataLength = int64(math.Ceil(float64(info.Meta.DataLength) * float64(scopedRows) / float64(totalRows)))
	}
	if info.Meta.IndexLength > 0 {
		metaCopy.IndexLength = int64(math.Ceil(float64(info.Meta.IndexLength) * float64(scopedRows) / float64(totalRows)))
	}
	statsCopy := (*db.TableStats)(nil)
	if info.Stats != nil {
		copy := *info.Stats
		copy.TotalRows = scopedRows
		copy.TotalPages = scopedPages
		statsCopy = &copy
	}
	pageCopy := (*db.PageConfig)(nil)
	if info.PageConfig != nil {
		copy := *info.PageConfig
		copy.TotalRows = scopedRows
		copy.EstimatedPages = scopedPages
		copy.DataLength = metaCopy.DataLength
		pageCopy = &copy
	}
	scoped := &db.TableInfo{
		Meta:               &metaCopy,
		Stats:              statsCopy,
		PageConfig:         pageCopy,
		Columns:            info.Columns,
		ColIndexes:         info.ColIndexes,
		FirstColIndexes:    info.FirstColIndexes,
		CompositeIndexCols: info.CompositeIndexCols,
		Indexes:            info.Indexes,
	}
	return scoped, partitionPruningResult{
		Pruned: true, Explicit: explicit, Selected: partitionNames(selected), Total: len(partitions),
		Rows: scopedRows, Pages: scopedPages, Warning: warning,
	}, nil
}

func selectTablePartitions(table *explain.VirtualTable, partitions []*db.PartitionMeta) ([]*db.PartitionMeta, string, error) {
	if table.TableName != nil && len(table.TableName.PartitionNames) > 0 {
		byName := make(map[string][]*db.PartitionMeta, len(partitions))
		for _, partition := range partitions {
			byName[strings.ToLower(partition.Name)] = append(byName[strings.ToLower(partition.Name)], partition)
			if partition.SubpartitionName != "" {
				byName[strings.ToLower(partition.SubpartitionName)] = append(byName[strings.ToLower(partition.SubpartitionName)], partition)
			}
		}
		selected := make([]*db.PartitionMeta, 0, len(table.TableName.PartitionNames))
		seen := make(map[*db.PartitionMeta]bool)
		for _, name := range table.TableName.PartitionNames {
			matches := byName[name.L]
			if len(matches) == 0 {
				return nil, "", fmt.Errorf("partition %s is absent from metadata", name.O)
			}
			for _, partition := range matches {
				if !seen[partition] {
					selected = append(selected, partition)
					seen[partition] = true
				}
			}
		}
		return selected, "partition cardinalities come from information_schema estimates", nil
	}
	if table.TableAccess != nil && len(table.TableAccess.Partitions) > 0 {
		wanted := make(map[string]bool, len(table.TableAccess.Partitions))
		for _, name := range table.TableAccess.Partitions {
			wanted[strings.ToLower(strings.TrimSpace(name))] = true
		}
		selected := make([]*db.PartitionMeta, 0, len(partitions))
		for _, partition := range partitions {
			if partition == nil {
				continue
			}
			if wanted[strings.ToLower(partition.Name)] ||
				(partition.SubpartitionName != "" && wanted[strings.ToLower(partition.SubpartitionName)]) {
				selected = append(selected, partition)
			}
		}
		if len(selected) > 0 {
			return selected, "partition pruning reuses the exact native EXPLAIN partition set", nil
		}
	}

	method := strings.ToUpper(strings.TrimSpace(partitions[0].Method))
	expression := simplePartitionColumn(partitions[0].Expression)
	if expression == "" || table.GetWhereDNF() == nil {
		return partitions, "", nil
	}
	var selected []*db.PartitionMeta
	switch method {
	case "RANGE", "RANGE COLUMNS":
		selected = pruneRangePartitions(partitions, expression, table.GetWhereDNF())
	case "LIST", "LIST COLUMNS":
		selected = pruneListPartitions(partitions, expression, table.GetWhereDNF())
	default:
		return partitions, "", nil
	}
	if len(selected) == 0 {
		// An empty result may mean either a contradictory predicate or a parser
		// limitation. Keep all partitions to avoid an unsafe underestimate.
		return partitions, "partition predicate could not be safely mapped to metadata boundaries", nil
	}
	return selected, "partition pruning uses information_schema boundary and cardinality estimates", nil
}

func simplePartitionColumn(expression string) string {
	expression = strings.TrimSpace(strings.ReplaceAll(expression, "`", ""))
	if dot := strings.LastIndex(expression, "."); dot >= 0 {
		expression = expression[dot+1:]
	}
	if expression == "" || strings.ContainsAny(expression, "() +-*/,") {
		return ""
	}
	return strings.ToLower(expression)
}

type numericConstraint struct {
	values        []float64
	low, high     float64
	hasLow        bool
	hasHigh       bool
	lowInclusive  bool
	highInclusive bool
}

func partitionConstraints(dnf *explain.DNFResult, column string) ([]numericConstraint, bool) {
	if dnf == nil || len(dnf.Conjuncts) == 0 {
		return nil, false
	}
	constraints := make([]numericConstraint, 0, len(dnf.Conjuncts))
	for _, conjunct := range dnf.Conjuncts {
		constraint := numericConstraint{}
		matched := false
		for _, condition := range conjunct.OpConditions.Data() {
			if condition == nil || !strings.EqualFold(condition.ColumnL, column) {
				continue
			}
			switch condition.Code {
			case explain.OpConditionCodeEq:
				if value, ok := numericValue(condition.Value); ok {
					constraint.values = append(constraint.values, value)
					matched = true
				}
			case explain.OpConditionCodeIn:
				if values, ok := condition.Value.([]any); ok {
					for _, raw := range values {
						if value, ok := numericValue(raw); ok {
							constraint.values = append(constraint.values, value)
							matched = true
						}
					}
				}
			case explain.OpConditionCodeRange:
				value, ok := numericValue(condition.Value)
				if !ok {
					continue
				}
				matched = true
				switch condition.Op {
				case parser.OpGT, parser.OpGE:
					if !constraint.hasLow || value > constraint.low {
						constraint.low, constraint.hasLow = value, true
						constraint.lowInclusive = condition.Op == parser.OpGE
					}
				case parser.OpLT, parser.OpLE:
					if !constraint.hasHigh || value < constraint.high {
						constraint.high, constraint.hasHigh = value, true
						constraint.highInclusive = condition.Op == parser.OpLE
					}
				}
			}
		}
		// With OR/DNF, one unconstrained branch can reach every partition.
		if !matched {
			return nil, false
		}
		constraints = append(constraints, constraint)
	}
	return constraints, true
}

func pruneRangePartitions(partitions []*db.PartitionMeta, column string, dnf *explain.DNFResult) []*db.PartitionMeta {
	constraints, ok := partitionConstraints(dnf, column)
	if !ok {
		return partitions
	}
	result := make([]*db.PartitionMeta, 0, len(partitions))
	lower := math.Inf(-1)
	for _, partition := range partitions {
		upper := math.Inf(1)
		if !strings.EqualFold(strings.TrimSpace(partition.Description), "MAXVALUE") {
			value, err := strconv.ParseFloat(strings.Trim(strings.TrimSpace(partition.Description), "'\""), 64)
			if err != nil {
				return partitions
			}
			upper = value
		}
		for _, constraint := range constraints {
			if rangePartitionMayMatch(lower, upper, constraint) {
				result = append(result, partition)
				break
			}
		}
		lower = upper
	}
	return result
}

func rangePartitionMayMatch(lower, upper float64, constraint numericConstraint) bool {
	if len(constraint.values) > 0 {
		for _, value := range constraint.values {
			if value >= lower && value < upper {
				return true
			}
		}
		return false
	}
	queryLow, queryHigh := math.Inf(-1), math.Inf(1)
	if constraint.hasLow {
		queryLow = constraint.low
		if !constraint.lowInclusive {
			queryLow = math.Nextafter(queryLow, math.Inf(1))
		}
	}
	if constraint.hasHigh {
		queryHigh = constraint.high
		if constraint.highInclusive {
			queryHigh = math.Nextafter(queryHigh, math.Inf(1))
		}
	}
	return queryHigh > lower && queryLow < upper
}

func pruneListPartitions(partitions []*db.PartitionMeta, column string, dnf *explain.DNFResult) []*db.PartitionMeta {
	constraints, ok := partitionConstraints(dnf, column)
	if !ok {
		return partitions
	}
	wanted := make(map[float64]struct{})
	for _, constraint := range constraints {
		if len(constraint.values) == 0 {
			return partitions
		}
		for _, value := range constraint.values {
			wanted[value] = struct{}{}
		}
	}
	result := make([]*db.PartitionMeta, 0, len(partitions))
	for _, partition := range partitions {
		for _, raw := range strings.Split(partition.Description, ",") {
			value, err := strconv.ParseFloat(strings.Trim(strings.TrimSpace(raw), "'\""), 64)
			if err != nil {
				return partitions
			}
			if _, ok := wanted[value]; ok {
				result = append(result, partition)
				break
			}
		}
	}
	return result
}

func numericValue(value any) (float64, bool) {
	switch value := value.(type) {
	case int:
		return float64(value), true
	case int8:
		return float64(value), true
	case int16:
		return float64(value), true
	case int32:
		return float64(value), true
	case int64:
		return float64(value), true
	case uint:
		return float64(value), true
	case uint8:
		return float64(value), true
	case uint16:
		return float64(value), true
	case uint32:
		return float64(value), true
	case uint64:
		return float64(value), true
	case float32:
		return float64(value), true
	case float64:
		return value, true
	case string:
		parsed, err := strconv.ParseFloat(strings.Trim(value, "'\""), 64)
		return parsed, err == nil
	default:
		parsed, err := strconv.ParseFloat(fmt.Sprint(value), 64)
		return parsed, err == nil
	}
}

func partitionNames(partitions []*db.PartitionMeta) []string {
	names := make([]string, 0, len(partitions))
	for _, partition := range partitions {
		name := partition.Name
		if partition.SubpartitionName != "" {
			name = partition.SubpartitionName
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func addPartitionDetails(details map[string]any, result partitionPruningResult) {
	if details == nil || result.Total == 0 {
		return
	}
	details["partitions"] = append([]string(nil), result.Selected...)
	details["partitions_total"] = result.Total
	details["partition_pruned"] = result.Pruned
	details["partition_explicit"] = result.Explicit
}

func tableInfoMapWithScopedTable(all map[relation.Key]*db.TableInfo, key relation.Key,
	original, scoped *db.TableInfo) map[relation.Key]*db.TableInfo {
	result := make(map[relation.Key]*db.TableInfo, len(all)+1)
	for candidate, info := range all {
		result[candidate] = info
	}
	if _, ok := all[key]; ok {
		result[key] = scoped
		return result
	}
	var matched relation.Key
	matches := 0
	for candidate, info := range all {
		if info == original && strings.EqualFold(candidate.Table, key.Table) {
			matched = candidate
			matches++
		}
	}
	if matches == 1 {
		result[matched] = scoped
	} else if matches == 0 && key.Table != "" {
		result[key] = scoped
	}
	return result
}
