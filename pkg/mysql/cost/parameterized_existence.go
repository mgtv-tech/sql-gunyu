package cost

import (
	"math"
	"slices"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

const parameterizedExistenceStrategy = "PARAMETERIZED_EXISTS"
const parameterizedExistenceWarning = "ordered EXISTS prefix work assumes independent matches along the driving key; skew and joint probe selectivity are uncalibrated"

type existenceProbe struct {
	subquery         *LogicalSubquery
	lookup           *PlanNode
	child            *existenceProbe
	hit              float64
	repeatedBindings bool
	dependentProbes  float64
	cost             float64
	rowsRead         float64
}

// buildExistenceProbe follows the expression tree, preserving which matched
// row supplies the bindings for the next EXISTS. A missing complete lookup
// makes this alternative ineligible and leaves the regular plan available.
// Limit the depth of the modeled alternative alongside the rest of the search.
func (b *InternalWhatIfBackend) buildExistenceProbe(subquery *LogicalSubquery, parent *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions, depth int) *existenceProbe {
	return b.buildBoundExistenceProbe(subquery, parent, design, options, depth, existenceParentBindings(parent))
}

func (b *InternalWhatIfBackend) buildBoundExistenceProbe(subquery *LogicalSubquery, parent *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions, depth int, bindings map[string]int64) *existenceProbe {
	if subquery == nil || depth == 0 {
		return nil
	}
	q := subquery.Query
	stmt, ok := simpleExistsSelect(q)
	if !ok || stmt.Limit != nil || stmt.OrderBy != nil || len(q.Subqueries) > 1 {
		return nil
	}
	var nestedExpr parser.ExprNode
	if len(q.Subqueries) == 1 {
		nested := q.Subqueries[0]
		if !isPositiveExistsConjunct(stmt.Where, nested) {
			return nil
		}
		nestedExpr = nested.PredicateExpr
	}
	pop := b.parameterizedExistenceLookup(subquery, parent, q.Tables[0], nestedExpr, design, options, bindings)
	if pop == nil {
		return nil
	}
	probe := &existenceProbe{subquery: subquery, lookup: pop.lookup, repeatedBindings: pop.repeatedBindings,
		cost: pop.lookup.TotalCost, rowsRead: float64(pop.lookup.RowsExamined)}
	localMatch := 1.0
	if len(q.Subqueries) == 1 {
		probe.child = b.buildBoundExistenceProbe(q.Subqueries[0], q.Tables[0], design, options, depth-1, pop.childBindings)
		if probe.child == nil {
			return nil
		}
		localMatch = probe.child.hit
		probe.repeatedBindings = probe.repeatedBindings || probe.child.repeatedBindings
	}
	hit, attempts := pop.firstMatch(localMatch)
	probe.hit = hit
	if probe.child != nil {
		probe.dependentProbes = attempts
		probe.cost += probe.dependentProbes * probe.child.cost
		probe.rowsRead += probe.dependentProbes * probe.child.rowsRead
	}
	return probe
}

func (pop *existenceLookupPopulation) firstMatch(childHit float64) (hit, attempts float64) {
	if pop.exactLeafHit {
		return pop.coverage, pop.coverage
	}
	if pop.coverage <= 0 || childHit <= 0 {
		return 0, pop.mean
	}
	// Only covered keys can produce a row. At a covered key the mean is
	// mean/coverage. Under Poisson occupancy, thinning by the child's match
	// probability gives the chance of any success before exhausting this key.
	hit = pop.coverage * -math.Expm1(-pop.mean/pop.coverage*childHit)
	// E[attempts] * P(child succeeds) = P(at least one success).
	return hit, hit / childHit
}

func (probe *existenceProbe) plan() *PlanNode {
	if probe.child == nil {
		return probe.lookup
	}
	child := probe.child.plan()
	startup := probe.lookup.StartupCost
	indexes := probe.lookup.UsedIndexes
	if probe.dependentProbes > 0 {
		startup = math.Min(probe.cost, startup+math.Min(1, probe.dependentProbes)*child.StartupCost)
		indexes = mergeIndexRefs(indexes, child.UsedIndexes)
	}
	return &PlanNode{
		Operator: PlanFirstMatch, Children: []*PlanNode{probe.lookup, child},
		StartupCost: startup, RunCost: probe.cost - startup, TotalCost: probe.cost,
		OutputRows: 1, CostRows: 1, RowsExamined: clampRows(probe.rowsRead),
		UsedIndexes: indexes,
		Properties:  PhysicalProperties{ParameterizedBy: probe.lookup.Properties.ParameterizedBy},
		Pipeline:    true,
		Details: map[string]any{
			"strategy": parameterizedExistenceStrategy, "location": probe.child.subquery.Location,
			"hit_probability": probe.hit, "dependent_probes_per_binding": probe.dependentProbes,
		},
	}
}

type existencePrefixWork struct {
	bindings int64
	total    float64
	examined int64
}

func costExistencePrefix(path *AccessPathEstimate, probe *existenceProbe, required int64) existencePrefixWork {
	available := path.OutputRows
	work := existencePrefixWork{bindings: available, total: path.TotalCost + float64(available)*probe.cost,
		examined: clampRows(float64(path.RowsExamined) + float64(available)*probe.rowsRead)}
	// If the estimated matches cannot satisfy the row goal, consume all
	// input. Repeated values share an EXISTS outcome and can occur in runs in
	// index order; marginal frequencies cannot price an independent prefix.
	if available <= 0 || required <= 0 || probe.repeatedBindings || probe.hit <= 0 ||
		float64(required) >= float64(available)*probe.hit {
		return work
	}
	work.bindings = minInt64(available, clampRows(math.Ceil(float64(required)/probe.hit)))
	fraction := float64(work.bindings) / float64(available)
	work.total = path.StartupCost + fraction*path.RunCost + float64(work.bindings)*probe.cost
	work.examined = clampRows(fraction*float64(path.RowsExamined) + float64(work.bindings)*probe.rowsRead)
	return work
}

type existenceDriver struct {
	table   *LogicalTable
	info    *db.TableInfo
	design  *PhysicalDesign
	options OptimizeOptions
	indexes []*db.VirtualIndex
	fixed   map[string]bool
	pk      string
}

func (d existenceDriver) ordering(path *AccessPathEstimate) ([]OrderKey, orderSupport) {
	switch path.AccessMethod {
	case AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexRangeScan, AccessMethodIndexScan:
	default:
		return nil, orderUnsupported
	}
	if len(path.UsedIndexes) != 1 {
		return nil, orderUnsupported
	}
	for _, index := range d.indexes {
		if index == nil || index.Name != path.UsedIndexes[0].Name {
			continue
		}
		key := *index
		if !index.IsPrimary && d.pk != "" && !slices.Contains(index.ColumnsL, d.pk) {
			key.ColumnsL = append(slices.Clone(index.ColumnsL), d.pk)
		}
		return indexOrder(&key, d.table.Node, d.info, d.design, d.options.PlanConstraints, d.fixed)
	}
	return nil, orderUnsupported
}

func (b *InternalWhatIfBackend) compareParameterizedExistence(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions, paths []*AccessPathEstimate, estimate *QueryPlanEstimate) {
	original := estimate.Root
	stmt, ok := simpleExistsSelect(query)
	if !ok || len(query.Subqueries) != 1 || stmt.OrderBy == nil || stmt.Limit == nil ||
		original == nil || original.Operator != PlanLimit || len(original.Children) != 1 || original.Children[0] == nil ||
		query.Tables[0].Node.OrderFields.Len() != len(stmt.OrderBy.Items) || queryCalculatesFoundRows(query) {
		return
	}
	count, countOK := planDetailInt64(original.Details, "count")
	offset, offsetOK := planDetailInt64(original.Details, "offset")
	if !countOK || !offsetOK || count <= 0 || offset < 0 {
		return
	}
	subquery := query.Subqueries[0]
	if !isPositiveExistsConjunct(stmt.Where, subquery) {
		return
	}
	table := query.Tables[0]
	info := b.tableInfoForLogical(table)
	if info == nil || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") || len(info.Meta.Partitions) != 0 {
		return
	}
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeOrderBy, options.PlanConstraints)
	if err != nil {
		return
	}
	driver := existenceDriver{table: table, info: info, design: design, options: options,
		indexes: resolved.Indexes, fixed: fixedOrderColumns(table.Node, info)}
	if stats := info.GetStats(); stats != nil && stats.OptimizerSwitches.UsesIndexExtensions() {
		if pk := info.GetPrimaryKeyColumns("", ""); len(pk) == 1 {
			driver.pk = pk[0]
		}
	}
	var probe *existenceProbe
	var checkedProbes bool
	required := limitRequiredRows(count, offset)
	unknownCost := math.Inf(1)
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		_, support := driver.ordering(path)
		if path.OutputRows <= 0 || support == orderUnsupported {
			return math.Inf(1)
		}
		if !checkedProbes {
			probe = b.buildExistenceProbe(subquery, table, design, options, 5)
			checkedProbes = true
		}
		if probe == nil {
			return math.Inf(1)
		}
		work := costExistencePrefix(path, probe, required)
		if work.total >= original.TotalCost {
			return math.Inf(1)
		}
		if support == orderUnknown {
			unknownCost = math.Min(unknownCost, work.total)
			return math.Inf(1)
		}
		return work.total
	})
	// If missing direction or prefix metadata can change the winner, neither a
	// saving nor adoption of a hypothetical ordered index can be established.
	work := existencePrefixWork{total: original.TotalCost}
	if path != nil {
		work = costExistencePrefix(path, probe, required)
	}
	if unknownCost < original.TotalCost && unknownCost <= work.total {
		*estimate = QueryPlanEstimate{UnsupportedScope: true,
			Unsupported: []string{"whole-query ORDER BY comparison requires existing index key directions or prefix lengths"}}
		return
	}
	if path == nil {
		return
	}
	node := path.PlanNode(logicalRelationKey(table), table.RealName, table.Alias)
	boundAccessDetails(node.Details, table.Node)
	node.Properties.Ordering, _ = driver.ordering(path)
	full := buildFirstMatchSubqueryPlan(node, probe.plan(), path.OutputRows, subquery)
	full.RowsExamined = costExistencePrefix(path, probe, math.MaxInt64).examined
	full.OutputRows = original.Children[0].OutputRows
	full.CostRows = 0
	if expected := math.Floor(float64(path.OutputRows) * probe.hit); expected > 0 {
		full.CostRows = clampRows(expected)
	}
	full.Details["strategy"] = parameterizedExistenceStrategy
	full.Details["hit_probability"] = probe.hit

	// The child records complete work. LIMIT records the demanded prefix
	// using the same calculation that selected the path.
	limited := buildLimitPlanWithCostPolicy(full, count, offset, false, false)
	limited.TotalCost = work.total
	limited.StartupCost = math.Min(full.StartupCost, work.total)
	limited.RunCost = work.total - limited.StartupCost
	limited.RowsExamined = work.examined
	limited.Details["processed_outer_bindings"] = work.bindings
	if full.CostRows == 0 {
		limited.CostRows = 0
	}
	estimate.Root = limited
	estimate.Confidence = minFloat(estimate.Confidence, 0.65)
	estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, parameterizedExistenceWarning))
	finalizePlanEstimate(estimate)
}
