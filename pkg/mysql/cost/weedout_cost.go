package cost

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

// A weedout at the start of a join has one build. sql_planner.cc charges
// one temporary read per input probe and one write per distinct stored key.
// A bound on surviving keys does not establish their actual cardinality.
type weedoutWork struct {
	probes              uint64
	minKeys, maxKeys    int64
	keyBytes, heapBytes uint64
}

type weedoutCharge struct {
	lower, upper float64
	storage      string
}

func (w weedoutWork) charge(model *costModel) weedoutCharge {
	minK := maxInt64(w.minKeys, 0)
	maxK := maxInt64(w.maxKeys, minK)
	lo, hi := uint64(minK), uint64(maxK)
	charge := weedoutCharge{lower: math.Inf(1)}
	add := func(storage string, first, last uint64, create, row float64) {
		cost := func(keys uint64) float64 {
			return create + (float64(w.probes)+float64(keys))*row
		}
		charge.lower = math.Min(charge.lower, cost(first))
		charge.upper = math.Max(charge.upper, cost(last))
		if charge.storage == "" {
			charge.storage = storage
		} else {
			charge.storage = "MEMORY_OR_DISK"
		}
	}
	if w.heapBytes == 0 || w.keyBytes == 0 {
		add("MEMORY", lo, hi, model.MemoryTempTableCreateCost, model.MemoryTempTableRowCost)
		add("DISK", lo, hi, model.DiskTempTableCreateCost, model.DiskTempTableRowCost)
		return charge
	}
	// Native tests keys * ref_length < max_heap_table_size. Divide first
	// to retain the strict boundary without overflowing large populations.
	maxMemoryKeys := (w.heapBytes - 1) / w.keyBytes
	if lo <= maxMemoryKeys {
		add("MEMORY", lo, min(hi, maxMemoryKeys), model.MemoryTempTableCreateCost, model.MemoryTempTableRowCost)
	}
	if hi > maxMemoryKeys {
		add("DISK", max(lo, maxMemoryKeys+1), hi, model.DiskTempTableCreateCost, model.DiskTempTableRowCost)
	}
	return charge
}

func (w weedoutWork) record(details map[string]any, cost weedoutCharge) {
	details["temp_cost_lower"], details["temp_cost_upper"] = cost.lower, cost.upper
	details["temp_storage"] = cost.storage
	details["temp_probes"], details["temp_writes_lower"], details["temp_writes_upper"] = w.probes, w.minKeys, w.maxKeys
	if w.keyBytes > 0 {
		details["temp_key_bytes"] = w.keyBytes
	}
	if w.heapBytes > 0 {
		details["max_heap_table_size"] = w.heapBytes
	}
}

func (b *InternalWhatIfBackend) weedoutHeapBytes() uint64 {
	if limit, live := b.DBCtx.SessionMaxHeapTableSize(); live {
		return limit
	}
	var budget uint64
	for _, info := range b.TableInfos {
		if info == nil || info.Stats == nil || info.Stats.MaxHeapTableSize == 0 {
			return 0
		}
		if budget != 0 && budget != info.Stats.MaxHeapTableSize {
			return 0
		}
		budget = info.Stats.MaxHeapTableSize
	}
	return budget
}

// InnoDB's ref_length for a declared clustered key is MySQL key_length,
// including the length prefix on variable-width parts. Unknown encodings
// and prefix lengths do not establish the width of a stored identity.
func weedoutRowIDWidth(info *db.TableInfo, table *LogicalTable, design *PhysicalDesign) uint64 {
	if info == nil || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") || len(info.Meta.Partitions) > 0 {
		return 0
	}
	for _, idx := range design.AvailableIndexes(logicalRelationKey(table)) {
		if !idx.IsPrimary {
			continue
		}
		var total uint64
		for i, col := range idx.ColumnsL {
			if !info.IndexPartCoversValue(idx, i) {
				return 0
			}
			width := weedoutColumnWidth(info.GetColumn(col))
			if width == 0 || width > math.MaxUint64-total {
				return 0
			}
			total += width
		}
		return total
	}
	return 0
}

// The legacy IN operator stores its projected inner value, not a clustered
// row reference. Only fixed, non-null scalar widths are modeled for that state.
func weedoutINWidth(info *db.TableInfo, column string) uint64 {
	if info == nil {
		return 0
	}
	c := info.GetColumn(column)
	if c == nil || c.IsNullable {
		return 0
	}
	switch strings.ToLower(c.DataType) {
	case "char", "binary", "varchar", "varbinary":
		return 0
	}
	return weedoutColumnWidth(c)
}

func weedoutColumnWidth(c *db.TableColumnMeta) uint64 {
	if c == nil {
		return 0
	}
	switch strings.ToLower(c.DataType) {
	case "tinyint", "bool", "boolean", "year":
		return 1
	case "smallint", "enum":
		return 2
	case "mediumint", "date", "time":
		return 3
	case "int", "integer", "float", "timestamp":
		return 4
	case "bigint", "double", "real", "datetime", "set":
		return 8
	case "decimal", "numeric":
		if c.NumericPrecision <= 0 {
			return 8
		}
		return uint64((c.NumericPrecision + 8) / 9 * 4)
	case "bit":
		if c.NumericPrecision <= 0 {
			return 8
		}
		return uint64((c.NumericPrecision + 7) / 8)
	case "char", "binary", "varchar", "varbinary":
		if c.CharacterOctetLength > 0 {
			width := uint64(c.CharacterOctetLength)
			if strings.EqualFold(c.DataType, "varchar") || strings.EqualFold(c.DataType, "varbinary") {
				width += 2
			}
			return width
		}
	}
	return 0
}

const (
	weedoutCostWarning         = "Duplicate Weedout is priced at the upper end of its temporary-table cost interval. The session budget, key width or distinct population is uncertain."
	competingCostLowerDeltaKey = "competing_cost_lower_delta"
	probeTempCostLowerKey      = "probe_temp_cost_lower"
	probeTempCostUpperKey      = "probe_temp_cost_upper"
)

func materializeCorrelationWidth(info *db.TableInfo, correlations []LogicalJoinPredicate) uint64 {
	if info == nil || len(correlations) == 0 {
		return 0
	}
	seen := make(map[string]bool, len(correlations))
	var total uint64
	for _, p := range correlations {
		inner, _, ok := splitInnerOuterCorrelation(p)
		if !ok || inner.Column == "" || seen[inner.Column] {
			continue
		}
		seen[inner.Column] = true
		c := info.GetColumn(inner.Column)
		if c == nil || c.IsNullable {
			return 0
		}
		width := weedoutColumnWidth(c)
		if width == 0 || width > math.MaxUint64-total {
			return 0
		}
		total += width
	}
	return total
}

func finiteIntervalSlack(details map[string]any, lowerKey, upperKey string) float64 {
	if details == nil {
		return 0
	}
	lo, lok := details[lowerKey].(float64)
	hi, hok := details[upperKey].(float64)
	if lok && hok && !math.IsNaN(lo) && !math.IsNaN(hi) && !math.IsInf(lo, 0) && !math.IsInf(hi, 0) && hi > lo {
		return hi - lo
	}
	return 0
}

func planDetailExecutions(details map[string]any) float64 {
	if details == nil {
		return 0
	}
	switch v := details["executions"].(type) {
	case int64:
		if v > 0 {
			return float64(v)
		}
	case int:
		if v > 0 {
			return float64(v)
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			return v
		}
	}
	return 0
}

func planCostIntervalSlack(node *PlanNode, executions float64) float64 {
	if node == nil || executions <= 0 {
		return 0
	}
	var slack float64
	switch node.Operator {
	case PlanDuplicateWeedout, PlanSubqueryMaterialize:
		slack += finiteIntervalSlack(node.Details, "temp_cost_lower", "temp_cost_upper") * executions
	case PlanLimit:
		slack += finiteIntervalSlack(node.Details, probeTempCostLowerKey, probeTempCostUpperKey) * executions
	}
	if delta, ok := node.Details[competingCostLowerDeltaKey].(float64); ok && !math.IsNaN(delta) && !math.IsInf(delta, 0) && delta > 0 {
		slack += delta * executions
	}
	for i, child := range node.Children {
		childExec := executions
		if i == 1 && (node.Operator == PlanCorrelatedSubquery || node.Operator == PlanFirstMatch) {
			if n := planDetailExecutions(node.Details); n > 0 {
				childExec = executions * n
			}
		}
		slack += planCostIntervalSlack(child, childExec)
	}
	return slack
}

func planLowerBoundCost(node *PlanNode) float64 {
	if node == nil {
		return math.Inf(1)
	}
	return math.Max(0, node.TotalCost-planCostIntervalSlack(node, 1))
}

// recordCompetingCostLowerBound preserves min_i L_i across legal competing plans
// for the same query block so conservative baseline-vs-candidate interval checks
// remain monotonic when a point-estimated plan wins on upper-bound cost.
func recordCompetingCostLowerBound(best *PlanNode, alternatives ...*PlanNode) bool {
	if best == nil {
		return false
	}
	bestLower := planLowerBoundCost(best)
	minLower := bestLower
	for _, other := range alternatives {
		if other == nil || other == best {
			continue
		}
		if otherLower := planLowerBoundCost(other); otherLower < minLower {
			minLower = otherLower
		}
	}
	if minLower+1e-12 >= bestLower {
		return false
	}
	if best.Details == nil {
		best.Details = make(map[string]any)
	}
	prev, _ := best.Details[competingCostLowerDeltaKey].(float64)
	best.Details[competingCostLowerDeltaKey] = prev + (bestLower - minLower)
	return true
}

func hasWeedoutInterval(node *PlanNode) bool {
	if node == nil {
		return false
	}
	if node.Operator == PlanDuplicateWeedout {
		if finiteIntervalSlack(node.Details, "temp_cost_lower", "temp_cost_upper") > 0 {
			return true
		}
	}
	for _, child := range node.Children {
		if hasWeedoutInterval(child) {
			return true
		}
	}
	return false
}

// Complete sorts and limits above a blocking weedout retain the entire build.
// Preserve the competing lower bound min_i L_i on the selected plan and expose
// the comparison's dependence on the conservative endpoint when crossed.
func chooseWeedoutAlternative(warnings []string, plans ...*PlanNode) (*PlanNode, []string) {
	best := cheapestPlanNode(plans...)
	recordCompetingCostLowerBound(best, plans...)
	for _, other := range plans {
		if other == nil || other == best {
			continue
		}
		node := other
		for (node.Operator == PlanSort || node.Operator == PlanLimit) && len(node.Children) == 1 {
			node = node.Children[0]
		}
		if node.Operator != PlanDuplicateWeedout {
			continue
		}
		if slack := finiteIntervalSlack(node.Details, "temp_cost_lower", "temp_cost_upper"); slack > 0 && other.TotalCost-slack < best.TotalCost {
			return best, append(warnings, "A competing Duplicate Weedout could cost less within its temporary-table cost interval. Ranking uses the conservative upper estimate.")
		}
	}
	return best, warnings
}

// Only plans containing a membership operation can consume this session
// input. Include the effective key widths for those bindings, including
// nested blocks, without changing the logical statistics/census identity.
func (b *InternalWhatIfBackend) weedoutInputFingerprint(q *LogicalQuery, design *PhysicalDesign) string {
	var parts []string
	var visit func(*LogicalQuery)
	seen := map[*LogicalQuery]bool{}
	visit = func(block *LogicalQuery) {
		if block == nil || seen[block] {
			return
		}
		seen[block] = true
		for _, s := range block.Subqueries {
			if s == nil || s.Query == nil {
				continue
			}
			if !s.Correlated && s.Type == SubqueryTypeIn && s.OutputTableID >= 0 && s.OutputTableID < len(s.Query.Tables) {
				info := b.tableInfoForLogical(s.Query.Tables[s.OutputTableID])
				if info != nil {
					parts = append(parts, "in="+strconv.FormatUint(weedoutINWidth(info, s.OutputColumn), 10))
				}
			}
			if len(block.Tables) == 1 && s.Type == SubqueryTypeExists && b.allowsExistsStrategy(block, s, db.SemijoinWeedout) {
				table := block.Tables[0]
				parts = append(parts, "rowid="+strconv.FormatUint(weedoutRowIDWidth(b.tableInfoForLogical(table), table, design), 10))
			}
			if len(block.Tables) == 1 && s.Type == SubqueryTypeExists && len(s.Query.Tables) == 1 && b.allowsExistsStrategy(block, s, db.SemijoinMaterialize) {
				middle := s.Query.Tables[0]
				parts = append(parts, "mat="+strconv.FormatUint(materializeCorrelationWidth(b.tableInfoForLogical(middle), s.Correlations), 10))
			} else if keyParts, ok := b.multiTableExistsMaterializeKeys(block, s); ok {
				parts = append(parts, "mat="+strconv.FormatUint(b.materializeMultiTableKeyWidth(keyParts), 10))
			}
			visit(s.Query)
		}
		for _, t := range block.Tables {
			if t != nil {
				visit(t.SourceQuery)
			}
		}
		if block.SetOp != nil {
			for _, branch := range block.SetOp.Branches {
				visit(branch)
			}
		}
		if block.CTE != nil {
			visit(block.CTE.Definition)
		}
		ctes := block.CTEs
		if len(ctes) > 1 {
			ctes = append([]*LogicalCTE(nil), block.CTEs...)
			sort.SliceStable(ctes, func(i, j int) bool {
				if ctes[i] == nil || ctes[j] == nil {
					return ctes[i] != nil
				}
				return ctes[i].Name < ctes[j].Name
			})
		}
		for _, cte := range ctes {
			if cte != nil {
				visit(cte.Definition)
			}
		}
		if block.DML != nil {
			visit(block.DML.Read)
			visit(block.DML.Source)
		}
	}
	visit(q)
	if len(parts) == 0 {
		return ""
	}
	return "weedout=" + strconv.FormatUint(b.weedoutHeapBytes(), 10) + "/" + strings.Join(parts, ",")
}
