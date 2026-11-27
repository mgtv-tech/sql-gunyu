package cost

import (
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type materializeKeyPart struct {
	table  *LogicalTable
	column string
}

// buildMultiTableExistsMaterializePlan models MySQL 8.0.16+ Semi-Join
// Materialization (MaterializeLookup) for a positive correlated EXISTS whose
// inner block joins two or more tables independently of outer rows.
//
// The inner join is executed once and deduplicated into a temporary table keyed
// on the correlated inner column tuple. Each outer row then probes that unique
// temporary table once, preserving outer ordering without requiring an outer
// primary key.
func (b *InternalWhatIfBackend) buildMultiTableExistsMaterializePlan(query *LogicalQuery, outer, inner *PlanNode,
	subquery *LogicalSubquery, options OptimizeOptions) *PlanNode {
	if !options.WholeQueryCost || outer == nil || inner == nil {
		return nil
	}
	keyParts, ok := b.multiTableExistsMaterializeKeys(query, subquery)
	if !ok {
		return nil
	}

	model := NewCostContext(b.DBCtx).Cost
	buildInputRows := maxInt64(planCostRows(inner), 0)
	maxKeys := b.materializeDistinctUpperBound(buildInputRows, keyParts)
	minKeys := int64(0)
	keyBytes := b.materializeMultiTableKeyWidth(keyParts)
	heapBytes := b.weedoutHeapBytes()
	keyCost := float64(len(keyParts)) * model.KeyCompareCost

	buildWork := weedoutWork{
		probes:    0,
		minKeys:   minKeys,
		maxKeys:   maxKeys,
		keyBytes:  keyBytes,
		heapBytes: heapBytes,
	}
	buildCharge := buildWork.charge(model)
	buildKeyWork := float64(buildInputRows) * keyCost
	buildLower := buildCharge.lower + buildKeyWork
	buildUpper := buildCharge.upper + buildKeyWork

	temp := wrapPlanNode(inner, PlanSubqueryMaterialize, buildUpper, maxKeys, true)
	temp.CostRows = maxKeys
	temp.Properties.Materialized = true
	temp.Details = map[string]any{
		"strategy":          "MATERIALIZE_DISTINCT",
		"location":          subquery.Location,
		"binding_tuple":     joinPredicateDetails(subquery.Correlations),
		"input_rows":        buildInputRows,
		"temp_cost_lower":   buildLower,
		"temp_cost_upper":   buildUpper,
		"temp_storage":      buildCharge.storage,
		"temp_writes_lower": minKeys,
		"temp_writes_upper": maxKeys,
	}
	if keyBytes > 0 {
		temp.Details["temp_key_bytes"] = keyBytes
	}
	if heapBytes > 0 {
		temp.Details["max_heap_table_size"] = heapBytes
	}

	outerProbes := maxInt64(planCostRows(outer), 0)
	probeRowUpper := model.MemoryTempTableRowCost
	switch buildCharge.storage {
	case "DISK", "MEMORY_OR_DISK":
		probeRowUpper = model.DiskTempTableRowCost
	}
	probeCost := float64(outerProbes) * (keyCost + probeRowUpper)
	total := temp.TotalCost + outer.TotalCost + probeCost
	startup := temp.TotalCost + outer.StartupCost

	return &PlanNode{
		Operator:     PlanSemiJoin,
		Children:     []*PlanNode{outer, temp},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		CostRows:     planCostRows(outer),
		RowsExamined: clampRows(float64(temp.RowsExamined) + float64(outer.RowsExamined) + float64(outerProbes)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, temp.UsedIndexes),
		Properties:   PhysicalProperties{Ordering: append([]OrderKey(nil), outer.Properties.Ordering...)},
		Details: map[string]any{
			"location":          subquery.Location,
			"strategy":          "MATERIALIZE_LOOKUP",
			"executions":        outerProbes,
			"materialized_rows": maxKeys,
		},
		Pipeline: false,
	}
}

func (b *InternalWhatIfBackend) multiTableExistsMaterializeKeys(query *LogicalQuery, subquery *LogicalSubquery) ([]materializeKeyPart, bool) {
	if b == nil || query == nil || subquery == nil || subquery.Query == nil {
		return nil, false
	}
	if subquery.Type != SubqueryTypeExists || subquery.Location != "WHERE" || !subquery.Correlated ||
		subquery.HasResidualCorrelation || len(subquery.Correlations) == 0 {
		return nil, false
	}
	innerQuery := subquery.Query
	if len(innerQuery.Tables) < 2 || len(innerQuery.Subqueries) > 0 || queryHasOuterJoin(innerQuery) {
		return nil, false
	}
	if !b.allowsExistsStrategy(query, subquery, db.SemijoinMaterialize) {
		return nil, false
	}
	outerNames := make(map[string]bool, len(query.Tables)*2)
	for _, tbl := range query.Tables {
		if tbl == nil {
			continue
		}
		if tbl.Alias != "" {
			outerNames[strings.ToLower(tbl.Alias)] = true
		}
		if tbl.RealName != "" {
			outerNames[strings.ToLower(tbl.RealName)] = true
		}
	}
	for ref := range subquery.ReferencedOuterNames {
		if !outerNames[strings.ToLower(ref)] {
			return nil, false
		}
	}
	type keyID struct {
		tableID int
		column  string
	}
	seen := make(map[keyID]bool, len(subquery.Correlations))
	parts := make([]materializeKeyPart, 0, len(subquery.Correlations))
	for _, corr := range subquery.Correlations {
		if corr.Op != parser.OpEQ {
			return nil, false
		}
		innerRef, outerRef, ok := splitInnerOuterCorrelation(corr)
		if !ok || innerRef.Column == "" || outerRef.Column == "" || outerRef.Table == "" {
			return nil, false
		}
		if !outerNames[strings.ToLower(outerRef.Table)] {
			return nil, false
		}
		if innerRef.TableID < 0 || innerRef.TableID >= len(innerQuery.Tables) {
			return nil, false
		}
		innerTbl := innerQuery.Tables[innerRef.TableID]
		if innerTbl == nil || innerTbl.Node == nil || !innerTbl.Node.IsPhysical() {
			return nil, false
		}
		id := keyID{tableID: innerTbl.ID, column: strings.ToLower(innerRef.Column)}
		if seen[id] {
			continue
		}
		seen[id] = true
		parts = append(parts, materializeKeyPart{table: innerTbl, column: id.column})
	}
	if len(parts) == 0 {
		return nil, false
	}
	return parts, true
}

func (b *InternalWhatIfBackend) materializeMultiTableKeyWidth(parts []materializeKeyPart) uint64 {
	if b == nil || len(parts) == 0 {
		return 0
	}
	var total uint64
	for _, part := range parts {
		info := b.tableInfoForLogical(part.table)
		if info == nil {
			return 0
		}
		col := info.GetColumn(part.column)
		if col == nil || col.IsNullable {
			return 0
		}
		width := weedoutColumnWidth(col)
		if width == 0 || width > math.MaxUint64-total {
			return 0
		}
		total += width
	}
	return total
}

func (b *InternalWhatIfBackend) materializeDistinctUpperBound(buildInputRows int64, parts []materializeKeyPart) int64 {
	if buildInputRows <= 0 {
		return 0
	}
	bound := float64(buildInputRows)
	ndvProduct := 1.0
	allKnown := len(parts) > 0
	for _, part := range parts {
		info := b.tableInfoForLogical(part.table)
		if info == nil {
			allKnown = false
			break
		}
		ndv, _ := existenceKeyNDV(info, part.column)
		if ndv <= 0 || math.IsNaN(ndv) || math.IsInf(ndv, 0) {
			allKnown = false
			break
		}
		ndvProduct *= ndv
		if ndvProduct >= bound || math.IsInf(ndvProduct, 0) {
			break
		}
	}
	if allKnown && ndvProduct > 0 && ndvProduct < bound {
		bound = ndvProduct
	}
	return clampRows(bound)
}
