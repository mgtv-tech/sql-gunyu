package cost

import (
	"math"
	"slices"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

const maxExistenceProbeDepth = 5
const existenceProbeDepthTruncatedWarning = "parameterized EXISTS probe search truncated at nesting depth budget"
const parameterizedExistenceStrategy = "PARAMETERIZED_EXISTS"
const estimatedCensusPrefixWarning = "ordered EXISTS estimates an unmeasured outer prefix from the complete census, assuming uniformly distributed hits within the remaining interval"
const estimatedCensusLookupWarning = "ordered EXISTS inner lookup work is estimated because the access path does not establish the observed witness order"
const estimatedCensusReverseWorkWarning = "ordered EXISTS uses the known outer rank and estimates its inner work from the full census"
const materializedCensusWarning = "materialized membership uses observed build counts and in-memory temporary key costs"
const parameterizedExistenceWarning = "ordered EXISTS prefix work assumes independent matches along the driving key; skew and joint probe selectivity are uncalibrated"

// On a change of winner retain snapshot and metadata warnings while replacing
// the assumptions made only for the previous physical plan.
func withoutCensusPlanWarnings(warnings []string) []string {
	return slices.DeleteFunc(slices.Clone(warnings), func(s string) bool {
		return s == estimatedCensusLookupWarning || s == estimatedCensusPrefixWarning || s == estimatedCensusReverseWorkWarning || s == materializedCensusWarning
	})
}

type existenceProbe struct {
	subquery            *LogicalSubquery
	parent              *LogicalTable
	lookup              *PlanNode
	child               *existenceProbe
	children            []*existenceProbe
	hit                 float64
	nonNullOuterFrac    float64
	repeatedBindings    bool
	unconditionedFanout bool
	tier                EvidenceTier
	dependentProbes     float64
	cost                float64
	rowsRead            float64
}

// buildExistenceProbe follows the expression tree, preserving which matched
// row supplies the bindings for the next EXISTS. A missing complete lookup
// makes this alternative ineligible and leaves the regular plan available.
// Limit the depth of the modeled alternative alongside the rest of the search.
func (b *InternalWhatIfBackend) buildExistenceProbe(subquery *LogicalSubquery, parent *LogicalTable,
	design *PhysicalDesign, options OptimizeOptions, depth int) *existenceProbe {
	probe, _ := b.buildBoundExistenceProbeTyped(subquery, parent, nil, true, design, options, depth,
		existenceParentBindings(parent), existenceParentTypedBindings(parent, b.tableInfoForLogical(parent)))
	return probe
}

func (b *InternalWhatIfBackend) buildExistenceProbeWithBudget(subquery *LogicalSubquery, parent *LogicalTable,
	parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, depth int) (*existenceProbe, bool) {
	return b.buildBoundExistenceProbeTyped(subquery, parent, parentRedundant, singleOuterTable, design, options, depth,
		existenceParentBindings(parent), existenceParentTypedBindings(parent, b.tableInfoForLogical(parent)))
}

func (b *InternalWhatIfBackend) buildBoundExistenceProbe(subquery *LogicalSubquery, parent *LogicalTable,
	parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, depth int, bindings map[string]int64) (*existenceProbe, bool) {
	return b.buildBoundExistenceProbeTyped(subquery, parent, parentRedundant, singleOuterTable, design, options, depth, bindings, nil)
}

func (b *InternalWhatIfBackend) buildBoundExistenceProbeTyped(subquery *LogicalSubquery, parent *LogicalTable,
	parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, depth int, bindings map[string]int64,
	typedBindings map[string]TypedConstant) (*existenceProbe, bool) {
	if subquery == nil {
		return nil, false
	}
	if depth <= 0 {
		return nil, true
	}
	q := subquery.Query
	stmt, ok := simpleExistsSelect(q)
	if !ok || stmt.Limit != nil || stmt.OrderBy != nil {
		return nil, false
	}
	var allowedNested map[parser.ExprNode]bool
	if len(q.Subqueries) > 0 || len(q.redundantExistsExprs) > 0 {
		allowedNested = make(map[parser.ExprNode]bool, len(q.Subqueries)+len(q.redundantExistsExprs))
		for _, nested := range q.Subqueries {
			if !isPositiveExistsConjunct(stmt.Where, nested) {
				return nil, false
			}
			allowedNested[nested.PredicateExpr] = true
		}
		for expr := range q.redundantExistsExprs {
			allowedNested[expr] = true
		}
	}
	pop := b.parameterizedExistenceLookupTyped(subquery, parent, q.Tables[0], allowedNested, parentRedundant, singleOuterTable, design, options, bindings, typedBindings)
	if pop == nil {
		return nil, false
	}
	nonNullOuter := pop.effectiveNonNullOuterFrac()
	probe := &existenceProbe{subquery: subquery, parent: parent, lookup: pop.lookup,
		nonNullOuterFrac:    nonNullOuter,
		repeatedBindings:    pop.repeatedBindings,
		unconditionedFanout: pop.unconditionedFanout,
		tier:                pop.tier,
		cost:                pop.lookup.TotalCost, rowsRead: float64(pop.lookup.RowsExamined)}
	localMatch := 1.0
	childCost, childRows := 0.0, 0.0
	if len(q.Subqueries) > 0 {
		children := make([]*existenceProbe, 0, len(q.Subqueries))
		for _, nested := range q.Subqueries {
			child, truncated := b.buildBoundExistenceProbeTyped(nested, q.Tables[0], q.redundantExistsExprs, true, design, options, depth-1, pop.childBindings, pop.typedChildBindings)
			if child == nil {
				return nil, truncated
			}
			children = append(children, child)
		}
		probe.children = children
		if len(children) == 1 {
			probe.child = children[0]
		}
		// Evaluate sibling EXISTS conjuncts sequentially per candidate row;
		// a later sibling runs only when all earlier siblings matched.
		for _, child := range children {
			childCost += localMatch * child.cost
			childRows += localMatch * child.rowsRead
			localMatch *= child.hit
			probe.repeatedBindings = probe.repeatedBindings || child.repeatedBindings
			probe.unconditionedFanout = probe.unconditionedFanout || child.unconditionedFanout
			probe.tier = minEvidenceTier(probe.tier, child.tier)
		}
	}
	hit, attempts := pop.firstMatch(localMatch)
	probe.hit = hit
	if pop.useThreeStageWork && pop.binding != nil {
		// Recompute three-stage FirstMatch work with the actual child hit rate
		// and preserve explicit empty-seek, failure full-scan, and witness
		// short-circuit accounting.
		costCtx := NewCostContext(b.DBCtx)
		costCtx.wholeQueryCost = options.WholeQueryCost
		tableInfo := b.tableInfoForLogical(q.Tables[0])
		cSpan, fSpan := computeCandidateSpanGeometry(
			existenceLookupRequest{info: tableInfo},
			nil, pop.binding, pop.fanout, pop,
		)
		work := computeFirstMatchProbeWork(
			costCtx, tableInfo, pop.binding,
			cSpan, fSpan, pop.binding.IndexFilterSel, pop.binding.TableResidualSel,
			localMatch, pop.ndvQualUpper, len(probe.children) > 0,
		)
		updatedLookup := *pop.lookup
		updatedLookup.Details = cloneAccessPathDetails(pop.lookup.Details)
		updatedLookup.StartupCost = math.Min(work.Stage1EmptyCost, work.LocalCost)
		updatedLookup.RunCost = math.Max(0, work.LocalCost-updatedLookup.StartupCost)
		updatedLookup.TotalCost = work.LocalCost
		rowsExamined := clampRows(math.Max(1, work.ExpectedIndexReads))
		if work.SpanNonEmptyProb == 0 {
			rowsExamined = 1
		}
		if pop.binding.RangeSpanPart != nil && pop.binding.RangeSpanPart.SpanCount == 0 {
			rowsExamined = 0
		}
		updatedLookup.RowsExamined = rowsExamined
		if work.QualHitProb <= 0 {
			updatedLookup.OutputRows = 0
			updatedLookup.CostRows = 0
		} else {
			updatedLookup.OutputRows = 1
			updatedLookup.CostRows = 1
		}
		probe.lookup = &updatedLookup
		probe.cost = work.LocalCost
		probe.rowsRead = float64(rowsExamined)
		if nonNullOuter < 1 {
			probe.cost *= nonNullOuter
			probe.rowsRead *= nonNullOuter
		}
		if len(probe.children) > 0 {
			probe.dependentProbes = nonNullOuter * work.ExpectedChildProbes
			probe.cost += probe.dependentProbes * childCost
			probe.rowsRead += probe.dependentProbes * childRows
		}
		return probe, false
	}
	// FirstMatch stops at the first qualifying witness rather than reading the
	// full unconditioned ref fanout. Scale local lookup work by the stopping
	// fraction min(1, attempts/pop.mean) over pop.lookup.RowsExamined so an
	// unselective index still pays proportionally to its scanned entries while
	// accurate refs short-circuit to their expected witness count.
	nonNullAttempts := attempts
	if nonNullOuter > 0 && nonNullOuter < 1 {
		nonNullAttempts = attempts / nonNullOuter
	}
	if pop.lookup != nil && pop.lookup.RowsExamined > 1 {
		fullRows := float64(pop.lookup.RowsExamined)
		fraction := 1.0
		if pop.mean > 0 {
			fraction = math.Min(1, nonNullAttempts/pop.mean)
		} else if pop.coverage <= 0 {
			fraction = 0
		}
		effectiveRows := math.Min(fullRows, math.Max(1, fullRows*fraction))
		if effectiveRows < fullRows {
			shortCost := b.firstMatchLookupCost(q.Tables[0], pop.lookup, effectiveRows, design, options)
			shortLookup := *pop.lookup
			shortLookup.TotalCost = shortCost
			shortLookup.StartupCost = math.Min(pop.lookup.StartupCost, shortCost)
			shortLookup.RunCost = math.Max(0, shortCost-shortLookup.StartupCost)
			shortLookup.RowsExamined = clampRows(effectiveRows)
			shortLookup.OutputRows = minInt64(pop.lookup.OutputRows, shortLookup.RowsExamined)
			shortLookup.CostRows = minInt64(planCostRows(pop.lookup), shortLookup.RowsExamined)
			probe.lookup = &shortLookup
			probe.cost = shortCost
			probe.rowsRead = float64(shortLookup.RowsExamined)
		}
	}
	// Under ordinary '=' equality, outer rows with NULL correlation keys
	// immediately evaluate EXISTS to FALSE without probing the inner index.
	if nonNullOuter < 1 {
		probe.cost *= nonNullOuter
		probe.rowsRead *= nonNullOuter
	}
	if len(probe.children) > 0 {
		probe.dependentProbes = attempts
		probe.cost += probe.dependentProbes * childCost
		probe.rowsRead += probe.dependentProbes * childRows
	}
	return probe, false
}

// firstMatchLookupCost prices reading effectiveRows (<= lookup.RowsExamined)
// from a parameterized ref lookup under FirstMatch short-circuiting using the
// same buffer-pool-aware refReadCost model as full ref lookups.
func (b *InternalWhatIfBackend) firstMatchLookupCost(table *LogicalTable, lookup *PlanNode,
	effectiveRows float64, design *PhysicalDesign, options OptimizeOptions) float64 {
	if lookup == nil {
		return 0
	}
	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = options.WholeQueryCost
	info := b.tableInfoForLogical(table)
	var index *db.VirtualIndex
	if len(lookup.UsedIndexes) > 0 {
		if resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints); err == nil {
			for _, candidate := range resolved.Indexes {
				if candidate != nil && candidate.Name == lookup.UsedIndexes[0].Name {
					index = candidate
					break
				}
			}
		}
	}
	if index == nil || info == nil {
		ratio := effectiveRows / float64(lookup.RowsExamined)
		return math.Min(lookup.TotalCost, lookup.StartupCost+lookup.RunCost*ratio)
	}
	covered := options.WholeQueryCost && coveringIndexColumns(table.Node, index, info, true)
	readCost := refReadCost(costCtx, info, index, math.Max(1, effectiveRows), covered)
	return math.Min(lookup.TotalCost, readCost+effectiveRows*costCtx.Cost.RowEvaluateCost)
}

func (pop *existenceLookupPopulation) effectiveNonNullOuterFrac() float64 {
	if pop == nil {
		return 1
	}
	if !pop.hasNullableSide && pop.nonNullOuterFrac == 0 {
		return 1
	}
	if pop.nonNullOuterFrac < 0 {
		return 0
	}
	if pop.nonNullOuterFrac > 1 {
		return 1
	}
	return pop.nonNullOuterFrac
}

func (pop *existenceLookupPopulation) firstMatch(childHit float64) (hit, attempts float64) {
	nonNullOuter := pop.effectiveNonNullOuterFrac()
	if nonNullOuter <= 0 {
		return 0, 0
	}
	if pop.exactLeafHit {
		return nonNullOuter * pop.coverage, nonNullOuter * pop.coverage
	}
	if pop.coverage <= 0 || childHit <= 0 {
		return 0, nonNullOuter * pop.mean
	}
	// Only covered non-NULL keys can produce a row. At a covered key the mean is
	// mean/coverage. Under Poisson occupancy, thinning by the child's match
	// probability gives the chance of any success before exhausting this key.
	nonNullHit := pop.coverage * -math.Expm1(-pop.mean/pop.coverage*childHit)
	// E[attempts] * P(child succeeds) = P(at least one success).
	return nonNullOuter * nonNullHit, nonNullOuter * (nonNullHit / childHit)
}

func (probe *existenceProbe) plan() *PlanNode {
	if len(probe.children) == 0 {
		return probe.lookup
	}
	children := make([]*PlanNode, 0, 1+len(probe.children))
	children = append(children, probe.lookup)
	startup := probe.lookup.StartupCost
	indexes := probe.lookup.UsedIndexes
	for i, childProbe := range probe.children {
		child := childProbe.plan()
		children = append(children, child)
		if probe.dependentProbes > 0 {
			if i == 0 {
				startup = math.Min(probe.cost, startup+math.Min(1, probe.dependentProbes)*child.StartupCost)
			}
			indexes = mergeIndexRefs(indexes, child.UsedIndexes)
		}
	}
	return &PlanNode{
		Operator: PlanFirstMatch, Children: children,
		StartupCost: startup, RunCost: probe.cost - startup, TotalCost: probe.cost,
		OutputRows: 1, CostRows: 1, RowsExamined: clampRows(probe.rowsRead),
		UsedIndexes: indexes,
		Properties:  PhysicalProperties{ParameterizedBy: probe.lookup.Properties.ParameterizedBy},
		Pipeline:    true,
		Details: map[string]any{
			"strategy": parameterizedExistenceStrategy, "location": probe.children[0].subquery.Location,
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
	return costExistencePrefixWithCluster(path.OutputRows, path.RowsExamined, 0, path.StartupCost, path.RunCost, path.TotalCost, probe, required, 1.0)
}

func costExistencePrefixFromNode(outer *PlanNode, probe *existenceProbe, required int64) existencePrefixWork {
	if outer == nil {
		return existencePrefixWork{}
	}
	clusterSize, allowed := outerJoinClusterSize(outer, probe)
	p := probe
	if !allowed && probe != nil {
		noEarlyStop := *probe
		noEarlyStop.repeatedBindings = true
		p = &noEarlyStop
	}
	return costExistencePrefixWithCluster(planCostRows(outer), outer.RowsExamined, blockingStartupRowsExamined(outer),
		outer.StartupCost, outer.RunCost, outer.TotalCost, p, required, clusterSize)
}

// outerJoinClusterSize reports whether an outer node's streaming order yields
// distinct correlated bindings (possibly grouped into bounded 1-to-N join
// clusters when the correlated parent table is the join's driving leaf).
func outerJoinClusterSize(outer *PlanNode, probe *existenceProbe) (float64, bool) {
	if outer == nil || probe == nil || probe.repeatedBindings {
		return 1.0, false
	}
	joinRoot := outer
	for joinRoot != nil && joinRoot.Operator == PlanFirstMatch {
		if !joinRoot.Pipeline || len(joinRoot.Children) == 0 {
			return 1.0, false
		}
		joinRoot = joinRoot.Children[0]
	}
	if joinRoot == nil || !joinRoot.Pipeline {
		return 1.0, false
	}
	switch joinRoot.Operator {
	case PlanNestedLoopJoin, PlanLeftOuterJoin, PlanHashJoin:
	case PlanIndexScan, PlanTableScan, PlanFilter:
		return 1.0, true
	case PlanRightOuterJoin:
		return 1.0, false
	default:
		return 1.0, false
	}
	if probe.parent == nil || probe.parent.Node == nil {
		return 1.0, false
	}
	driver := joinRoot
	for driver != nil {
		if !driver.Pipeline {
			return 1.0, false
		}
		switch driver.Operator {
		case PlanNestedLoopJoin, PlanLeftOuterJoin, PlanHashJoin, PlanFilter:
			if len(driver.Children) == 0 {
				return 1.0, false
			}
			driver = driver.Children[0]
		case PlanIndexScan, PlanTableScan:
			if driver.Details["query_block_id"] != probe.parent.Node.QueryBlockID ||
				driver.Details["alias"] != probe.parent.Alias ||
				driver.Details["table"] != probe.parent.RealName {
				return 1.0, false
			}
			driverRows := maxInt64(planCostRows(driver), 1)
			joinRows := maxInt64(planCostRows(joinRoot), driverRows)
			return math.Max(1.0, float64(joinRows)/float64(driverRows)), true
		default:
			return 1.0, false
		}
	}
	return 1.0, false
}

func costExistencePrefixWork(available, rowsExamined int64, startupCost, runCost, totalCost float64, probe *existenceProbe, required int64) existencePrefixWork {
	return costExistencePrefixWithCluster(available, rowsExamined, 0, startupCost, runCost, totalCost, probe, required, 1.0)
}

func costExistencePrefixWithCluster(available, rowsExamined, fixedRows int64, startupCost, runCost, totalCost float64,
	probe *existenceProbe, required int64, clusterSize float64) existencePrefixWork {
	work := existencePrefixWork{bindings: available, total: totalCost + float64(available)*probe.cost,
		examined: clampRows(float64(rowsExamined) + float64(available)*probe.rowsRead)}
	// If the estimated matches cannot satisfy the row goal, consume all
	// input. Repeated values share an EXISTS outcome and can occur in runs in
	// index order; marginal frequencies cannot price an independent prefix.
	// Heuristic-tier probes strictly forbid outer LIMIT early-stop discounting.
	if available <= 0 || required <= 0 || probe.repeatedBindings || probe.hit <= 0 || probe.tier == EvidenceHeuristic {
		return work
	}
	if clusterSize < 1 {
		clusterSize = 1
	}
	var needed int64
	if clusterSize == 1 {
		if float64(required) >= float64(available)*probe.hit {
			return work
		}
		needed = minInt64(available, clampRows(math.Ceil(float64(required)/probe.hit)))
	} else {
		// Each driving parent row produces an expected cluster of clusterSize
		// joined rows sharing one EXISTS outcome. Accumulate enough hitting
		// clusters to satisfy required rows conservatively.
		clustersNeeded := math.Max(1, math.Ceil(float64(required)/clusterSize))
		expectedClusters := math.Ceil(clustersNeeded / probe.hit)
		needed = clampRows(math.Ceil(expectedClusters * clusterSize))
		if needed >= available {
			return work
		}
	}
	work.bindings = needed
	fraction := float64(work.bindings) / float64(available)
	work.total = startupCost + fraction*runCost + float64(work.bindings)*probe.cost
	streamable := maxInt64(rowsExamined-fixedRows, 0)
	work.examined = fixedRows + clampRows(fraction*float64(streamable)+float64(work.bindings)*probe.rowsRead)
	return work
}

// correlatedParentTable resolves the unique physical table in query that
// supplies all outer references of subquery's correlations.
func correlatedParentTable(query *LogicalQuery, subquery *LogicalSubquery) *LogicalTable {
	if query == nil || subquery == nil || len(query.Tables) == 0 || len(subquery.Correlations) == 0 {
		return nil
	}
	if len(query.Tables) == 1 {
		t := query.Tables[0]
		if t != nil && t.Node != nil && t.Node.IsPhysical() {
			return t
		}
		return nil
	}
	canon, ok := parentCanonicalizer(query)
	if !ok {
		return nil
	}
	var parent *LogicalTable
	for _, c := range subquery.Correlations {
		_, outRef, ok := splitInnerOuterCorrelation(c)
		if !ok || outRef.Table == "" {
			return nil
		}
		want := canon.Identifier(outRef.Table)
		var matched *LogicalTable
		for _, pt := range query.Tables {
			if pt == nil || pt.Node == nil || !pt.Node.IsPhysical() {
				continue
			}
			if canon.Identifier(pt.Alias) == want {
				matched = pt
				break
			}
		}
		if matched == nil {
			return nil
		}
		if parent != nil && parent.ID != matched.ID {
			return nil
		}
		parent = matched
	}
	return parent
}

// buildParameterizedExistencePlan constructs a parameterized FirstMatch probe
// candidate over an already-planned outer root (single table or join), with or
// without ORDER BY or LIMIT.
func (b *InternalWhatIfBackend) buildParameterizedExistencePlan(query *LogicalQuery, root *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions,
	outputRows, bound int64, bounded bool) (*PlanNode, *existenceProbe, bool) {
	if query == nil || root == nil || subquery == nil {
		return nil, nil, false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || !isPositiveExistsConjunct(stmt.Where, subquery) {
		return nil, nil, false
	}
	parent := correlatedParentTable(query, subquery)
	if parent == nil {
		return nil, nil, false
	}
	depthBudget := options.MaxExistenceProbeDepth
	if depthBudget <= 0 {
		depthBudget = maxExistenceProbeDepth
	}
	singleOuter := len(query.Tables) == 1
	probe, truncated := b.buildExistenceProbeWithBudget(subquery, parent, query.redundantExistsExprs, singleOuter, design, options, depthBudget)
	if probe == nil {
		return nil, nil, truncated
	}
	adjusted := *probe
	executions := maxInt64(planCostRows(root), 1)
	if bounded && executions > 0 {
		adjusted.hit = math.Min(adjusted.hit, float64(bound)/float64(executions))
	}
	inner := adjusted.plan()
	full := buildFirstMatchSubqueryPlan(root, inner, executions, subquery)
	full.RowsExamined = clampRows(float64(root.RowsExamined) + float64(executions)*adjusted.rowsRead)
	full.TotalCost = root.TotalCost + float64(executions)*adjusted.cost
	full.StartupCost = math.Min(full.TotalCost, root.StartupCost+inner.StartupCost)
	full.RunCost = math.Max(full.TotalCost-full.StartupCost, 0)
	full.OutputRows = outputRows
	full.CostRows = 0
	if expected := math.Floor(float64(executions) * adjusted.hit); expected > 0 {
		full.CostRows = clampRows(expected)
	}
	if bounded {
		full.OutputRows = minInt64(full.OutputRows, bound)
		full.CostRows = minInt64(full.CostRows, bound)
	}
	full.Details["strategy"] = parameterizedExistenceStrategy
	full.Details["hit_probability"] = adjusted.hit
	if adjusted.unconditionedFanout && queryBlockHasExternalBinding(query) {
		full.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}
	return full, &adjusted, false
}

// applyParameterizedExistenceLimit applies LIMIT early-stop prefix pricing when
// full is a direct single-table parameterized EXISTS probe without a blocking
// operator above it.
func applyParameterizedExistenceLimit(query *LogicalQuery, full *PlanNode, probe *existenceProbe, count, offset int64) (*PlanNode, bool, bool) {
	if query == nil || full == nil || probe == nil || count <= 0 || offset < 0 || queryCalculatesFoundRows(query) {
		return nil, false, false
	}
	if full.Operator != PlanFirstMatch || full.Details["strategy"] != parameterizedExistenceStrategy || len(full.Children) != 2 {
		return nil, false, false
	}
	if probe.tier == EvidenceHeuristic {
		return nil, false, false
	}
	outer := full.Children[0]
	if outer == nil || !outer.Pipeline {
		return nil, false, false
	}
	work := costExistencePrefixFromNode(outer, probe, limitRequiredRows(count, offset))
	limited := buildLimitPlanWithCostPolicy(full, count, offset, false, false)
	limited.TotalCost = work.total
	limited.StartupCost = math.Min(full.StartupCost, work.total)
	limited.RunCost = math.Max(work.total-limited.StartupCost, 0)
	limited.RowsExamined = work.examined
	limited.Details["processed_outer_bindings"] = work.bindings
	if full.CostRows == 0 {
		limited.CostRows = 0
	}
	return limited, true, work.bindings < planCostRows(outer)
}

type existenceDriver struct {
	table   *LogicalTable
	info    *db.TableInfo
	design  *PhysicalDesign
	options OptimizeOptions
	indexes []*db.VirtualIndex
	fixed   map[string]bool
}

func (d existenceDriver) orderProof(path *AccessPathEstimate) orderProof {
	switch path.AccessMethod {
	case AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodIndexRangeScan, AccessMethodIndexScan:
	default:
		return orderProof{}
	}
	if len(path.UsedIndexes) != 1 {
		return orderProof{}
	}
	for _, index := range d.indexes {
		if index == nil || index.Name != path.UsedIndexes[0].Name {
			continue
		}
		return indexOrderProof(index, d.table.Node, d.info, d.design, d.options.PlanConstraints, d.fixed, path.AccessMethod)
	}
	return orderProof{}
}

func (d existenceDriver) ordering(path *AccessPathEstimate) ([]OrderKey, orderSupport) {
	return d.orderProof(path).confirmed()
}

func collectAllPositiveWhereExists(query *LogicalQuery, stmt *parser.SelectStmt) ([]*LogicalSubquery, bool) {
	if query == nil || stmt == nil || len(query.Subqueries) == 0 {
		return nil, false
	}
	subs := make([]*LogicalSubquery, 0, len(query.Subqueries))
	for _, sub := range query.Subqueries {
		if sub == nil || sub.Query == nil {
			continue
		}
		if sub.Location != "WHERE" || !isPositiveExistsConjunct(stmt.Where, sub) {
			return nil, false
		}
		subs = append(subs, sub)
	}
	return subs, len(subs) > 0
}

func (b *InternalWhatIfBackend) buildParameterizedExistenceChain(query *LogicalQuery, whereSubs []*LogicalSubquery,
	design *PhysicalDesign, options OptimizeOptions) ([]*existenceProbe, *existenceProbe, bool) {
	depthBudget := options.MaxExistenceProbeDepth
	if depthBudget <= 0 {
		depthBudget = maxExistenceProbeDepth
	}
	singleOuter := len(query.Tables) == 1
	probes := make([]*existenceProbe, 0, len(whereSubs))
	for _, sub := range whereSubs {
		parent := correlatedParentTable(query, sub)
		if parent == nil {
			return nil, nil, false
		}
		probe, truncated := b.buildExistenceProbeWithBudget(sub, parent, query.redundantExistsExprs, singleOuter, design, options, depthBudget)
		if probe == nil {
			return nil, nil, truncated
		}
		probes = append(probes, probe)
	}
	if len(probes) > 1 {
		// Order independent conjunctive EXISTS probes by minimum expected cost
		// per eliminated binding (rank = cost / (1 - hit)), breaking ties stably.
		slices.SortStableFunc(probes, func(a, b *existenceProbe) int {
			ra := a.cost / math.Max(1.0-a.hit, 1e-9)
			rb := b.cost / math.Max(1.0-b.hit, 1e-9)
			if math.IsNaN(ra) {
				if math.IsNaN(rb) {
					return 0
				}
				return 1
			}
			if math.IsNaN(rb) {
				return -1
			}
			if ra < rb {
				return -1
			}
			if ra > rb {
				return 1
			}
			return 0
		})
	}
	combined := &existenceProbe{parent: probes[0].parent, tier: probes[0].tier}
	surviving := 1.0
	for _, p := range probes {
		combined.cost += surviving * p.cost
		combined.rowsRead += surviving * p.rowsRead
		surviving *= p.hit
		sameParent := combined.parent != nil && p.parent != nil && combined.parent.ID == p.parent.ID
		combined.repeatedBindings = combined.repeatedBindings || p.repeatedBindings || !sameParent
		combined.unconditionedFanout = combined.unconditionedFanout || p.unconditionedFanout
		combined.tier = minEvidenceTier(combined.tier, p.tier)
	}
	combined.hit = surviving
	return probes, combined, false
}

func buildChainedFirstMatchNode(outer *PlanNode, probes []*existenceProbe, bound int64, bounded bool,
	outputRows int64, query *LogicalQuery) *PlanNode {
	cur := outer
	surviving := float64(maxInt64(planCostRows(outer), 1))
	for i, p := range probes {
		exec := maxInt64(clampRows(surviving), 1)
		inner := p.plan()
		next := buildFirstMatchSubqueryPlan(cur, inner, exec, p.subquery)
		next.RowsExamined = clampRows(float64(cur.RowsExamined) + float64(exec)*p.rowsRead)
		next.TotalCost = cur.TotalCost + float64(exec)*p.cost
		next.StartupCost = math.Min(next.TotalCost, cur.StartupCost+inner.StartupCost)
		next.RunCost = math.Max(next.TotalCost-next.StartupCost, 0)
		nextHit := p.hit
		if len(probes) == 1 && bounded && exec > 0 {
			nextHit = math.Min(nextHit, float64(bound)/float64(exec))
		}
		surviving *= nextHit
		next.CostRows = 0
		if expected := math.Floor(surviving); expected > 0 {
			next.CostRows = clampRows(expected)
		}
		if i == len(probes)-1 {
			if bounded {
				next.CostRows = minInt64(next.CostRows, bound)
			}
			next.OutputRows = outputRows
			if bounded {
				next.OutputRows = minInt64(next.OutputRows, bound)
			}
		} else {
			next.OutputRows = maxInt64(next.CostRows, 1)
		}
		next.Details["strategy"] = parameterizedExistenceStrategy
		next.Details["hit_probability"] = nextHit
		if p.unconditionedFanout && queryBlockHasExternalBinding(query) {
			next.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
		}
		cur = next
	}
	return cur
}

func (b *InternalWhatIfBackend) compareParameterizedExistence(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions, paths []*AccessPathEstimate, estimate *QueryPlanEstimate) {
	if estimate == nil || estimate.Root == nil {
		return
	}
	original := estimate.Root
	stmt, ok := simpleExistsSelect(query)
	if !ok {
		return
	}
	whereSubs, ok := collectAllPositiveWhereExists(query, stmt)
	if !ok {
		return
	}
	hasOrderBy := stmt.OrderBy != nil && len(stmt.OrderBy.Items) > 0
	if hasOrderBy && query.Tables[0].Node.OrderFields.Len() != len(stmt.OrderBy.Items) {
		return
	}
	hasLimit := stmt.Limit != nil
	var count, offset int64
	if hasLimit {
		if original.Operator != PlanLimit || len(original.Children) != 1 || original.Children[0] == nil {
			return
		}
		var countOK, offsetOK bool
		count, countOK = planDetailInt64(original.Details, "count")
		offset, offsetOK = planDetailInt64(original.Details, "offset")
		if !countOK || !offsetOK || count <= 0 || offset < 0 {
			return
		}
	}
	// Observed nested census applies to single-EXISTS ordered queries (with or without LIMIT).
	if len(whereSubs) == 1 && hasOrderBy && !queryCalculatesFoundRows(query) {
		if observed := b.scopedObservedEvidence(query, options); observed != nil {
			b.compareObservedParameterizedExistence(query, design, options, paths, estimate, whereSubs[0], observed, hasLimit, count, offset)
			return
		}
	}

	var driver existenceDriver
	if hasOrderBy {
		driver, ok = b.orderedExistenceDriver(query, design, options)
		if !ok {
			return
		}
	}
	table := query.Tables[0]
	canEarlyStop := hasLimit && !queryCalculatesFoundRows(query)
	required := int64(math.MaxInt64)
	if canEarlyStop {
		required = limitRequiredRows(count, offset)
	}

	var probes []*existenceProbe
	var combined *existenceProbe
	var checkedProbes, probeTruncated bool
	var bound int64
	var bounded bool
	probeForPath := func(path *AccessPathEstimate) existenceProbe {
		p := *combined
		if len(whereSubs) == 1 && bounded {
			// Each success consumes a distinct outer row. The row goal cannot
			// be met early if too few possible middle witnesses exist.
			p.hit = math.Min(p.hit, float64(bound)/float64(path.OutputRows))
		}
		return p
	}

	unknownCost := math.Inf(1)
	originalIsParameterized := false
	if hasLimit {
		originalIsParameterized = original.Children[0].Details["strategy"] == parameterizedExistenceStrategy
	} else {
		originalIsParameterized = original.Details["strategy"] == parameterizedExistenceStrategy
	}
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		if path == nil || path.OutputRows <= 0 {
			return math.Inf(1)
		}
		support := orderSupported
		if hasOrderBy {
			_, support = driver.ordering(path)
			if support == orderUnsupported {
				return math.Inf(1)
			}
		}
		if !checkedProbes {
			probes, combined, probeTruncated = b.buildParameterizedExistenceChain(query, whereSubs, design, options)
			if combined != nil && len(whereSubs) == 1 {
				bound, bounded = b.nestedExistsModelRowBound(query, whereSubs[0])
			}
			checkedProbes = true
		}
		if combined == nil {
			return math.Inf(1)
		}
		boundedProbe := probeForPath(path)
		work := costExistencePrefix(path, &boundedProbe, required)
		if support == orderUnknown {
			if work.total < original.TotalCost || (originalIsParameterized && work.total <= original.TotalCost) {
				unknownCost = math.Min(unknownCost, work.total)
			}
			return math.Inf(1)
		}
		if work.total >= original.TotalCost {
			return math.Inf(1)
		}
		return work.total
	})
	// If missing direction or prefix metadata can change the winner, neither a
	// saving nor adoption of a hypothetical ordered index can be established.
	work := existencePrefixWork{total: original.TotalCost}
	if path != nil {
		boundedProbe := probeForPath(path)
		work = costExistencePrefix(path, &boundedProbe, required)
	}
	bestKnown := original.TotalCost
	if path != nil {
		bestKnown = math.Min(bestKnown, work.total)
	}
	if unknownCost <= bestKnown && (unknownCost < original.TotalCost || originalIsParameterized) {
		*estimate = QueryPlanEstimate{UnsupportedScope: true,
			Unsupported: []string{missingIndexOrderEvidence}}
		return
	}
	if path == nil {
		if probeTruncated {
			estimate.SearchTruncated = true
			estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, existenceProbeDepthTruncatedWarning))
		}
		return
	}

	node := path.PlanNode(logicalRelationKey(table), table.RealName, table.Alias)
	boundAccessDetails(node.Details, table.Node)
	if hasOrderBy {
		proof := driver.orderProof(path)
		node.Properties.Ordering, _ = proof.confirmed()
		if proof.scan != "" {
			node.Details["scan_direction"] = proof.scan
		}
	}
	fullOutputRows := original.OutputRows
	if hasLimit {
		fullOutputRows = original.Children[0].OutputRows
	}
	full := buildChainedFirstMatchNode(node, probes, bound, len(whereSubs) == 1 && bounded, fullOutputRows, query)

	result := full
	earlyStopped := false
	if hasLimit {
		if queryCalculatesFoundRows(query) || combined.tier == EvidenceHeuristic {
			result = buildLimitPlanWithFullInput(full, count, offset)
		} else {
			// The child records complete work. LIMIT records the demanded prefix
			// using the same calculation that selected the path.
			limited := buildLimitPlanWithCostPolicy(full, count, offset, false, false)
			limited.TotalCost = work.total
			limited.StartupCost = math.Min(full.StartupCost, work.total)
			limited.RunCost = math.Max(work.total-limited.StartupCost, 0)
			limited.RowsExamined = work.examined
			limited.Details["processed_outer_bindings"] = work.bindings
			if full.CostRows == 0 {
				limited.CostRows = 0
			}
			result = limited
			earlyStopped = work.bindings < path.OutputRows
		}
	}
	recordCompetingCostLowerBound(result, original)
	estimate.Root = result
	estimate.Confidence = minFloat(estimate.Confidence, 0.65)
	if earlyStopped {
		estimate.Warnings = append(estimate.Warnings, parameterizedExistenceWarning)
	}
	estimate.Warnings = uniqueCostStrings(estimate.Warnings)
	finalizePlanEstimate(estimate)
}

func (b *InternalWhatIfBackend) compareObservedParameterizedExistence(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions, paths []*AccessPathEstimate, estimate *QueryPlanEstimate,
	subquery *LogicalSubquery, observed *ScopedObservedEvidence, hasLimit bool, count, offset int64) {
	original := estimate.Root
	originalInner := original
	if hasLimit && original != nil && len(original.Children) > 0 && original.Children[0] != nil {
		originalInner = original.Children[0]
	}
	driver, ok := b.orderedExistenceDriver(query, design, options)
	if !ok {
		return
	}
	table := driver.table
	if observed.IsEmpty() {
		observed.CompareEmptyOuter(paths, driver, estimate)
		return
	}
	var probe *existenceProbe
	var checkedProbes, probeTruncated bool
	var bound int64
	var bounded bool
	depthBudget := options.MaxExistenceProbeDepth
	if depthBudget <= 0 {
		depthBudget = maxExistenceProbeDepth
	}
	probeForPath := func(path *AccessPathEstimate) existenceProbe {
		p := *probe
		if bounded {
			p.hit = math.Min(p.hit, float64(bound)/float64(path.OutputRows))
		}
		return p
	}
	var required int64
	if hasLimit {
		required = limitRequiredRows(count, offset)
	}
	prefix := observed.OrderedOuterPrefix(required, hasLimit)
	var innerScope observedInnerWorkScope
	price := func(path *AccessPathEstimate, p *existenceProbe) existencePrefixWork {
		contiguous := driver.observedOuterRange(path, observed.OuterFilters())
		return innerScope.PricePrefix(path, contiguous, prefix, p)
	}
	unknownCost := math.Inf(1)
	originalIsParameterized := originalInner != nil && originalInner.Details["strategy"] == parameterizedExistenceStrategy
	path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
		_, support := driver.ordering(path)
		if path.OutputRows <= 0 || support == orderUnsupported {
			return math.Inf(1)
		}
		if !checkedProbes {
			probe, probeTruncated = b.buildExistenceProbeWithBudget(subquery, table, query.redundantExistsExprs, len(query.Tables) == 1, design, options, depthBudget)
			if probe != nil {
				bound, bounded = b.nestedExistsModelRowBound(query, subquery)
				innerScope = observed.MeasuredInnerWork(probe, design)
			}
			checkedProbes = true
		}
		if probe == nil {
			return math.Inf(1)
		}
		boundedProbe := probeForPath(path)
		work := price(path, &boundedProbe)
		if support == orderUnknown {
			if work.total < original.TotalCost || (originalIsParameterized && work.total <= original.TotalCost) {
				unknownCost = math.Min(unknownCost, work.total)
			}
			return math.Inf(1)
		}
		if work.total >= original.TotalCost {
			return math.Inf(1)
		}
		return work.total
	})
	work := existencePrefixWork{total: original.TotalCost}
	if path != nil {
		boundedProbe := probeForPath(path)
		probe = &boundedProbe
		work = price(path, probe)
	}
	bestKnown := original.TotalCost
	if path != nil {
		bestKnown = math.Min(bestKnown, work.total)
	}
	if unknownCost <= bestKnown && (unknownCost < original.TotalCost || originalIsParameterized) {
		*estimate = QueryPlanEstimate{UnsupportedScope: true,
			Unsupported: []string{missingIndexOrderEvidence}}
		return
	}
	if path == nil {
		if probeTruncated {
			estimate.SearchTruncated = true
			estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, existenceProbeDepthTruncatedWarning))
		}
		return
	}
	node := path.PlanNode(logicalRelationKey(table), table.RealName, table.Alias)
	boundAccessDetails(node.Details, table.Node)
	node.Properties.Ordering, _ = driver.ordering(path)
	hits, bindings := observed.LogicalHits()
	outerCost, outerRows, contiguous := observed.PriceOuterPath(driver, path, bindings)
	node.TotalCost, node.RowsExamined = outerCost, outerRows
	node.StartupCost = math.Min(node.StartupCost, node.TotalCost)
	node.RunCost = node.TotalCost - node.StartupCost
	node.OutputRows, node.CostRows = bindings, bindings
	inner := innerScope.BuildInnerPlan(probe)
	full := buildFirstMatchSubqueryPlan(node, inner, bindings, subquery)
	full.RowsExamined = innerScope.FullRowsExamined(node, path, contiguous, probe)
	full.CostRows = hits
	probe.hit = float64(hits) / float64(bindings)
	full.OutputRows = originalInner.OutputRows
	full.Details["strategy"] = parameterizedExistenceStrategy
	full.Details["hit_probability"] = probe.hit
	if !innerScope.Matched && probe.unconditionedFanout && queryBlockHasExternalBinding(query) {
		full.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}

	resultNode := full
	if hasLimit {
		resultNode = buildLimitPlanWithCostPolicy(full, count, offset, false, false)
	}
	resultNode.TotalCost = work.total
	resultNode.StartupCost = math.Min(full.StartupCost, work.total)
	resultNode.RunCost = work.total - resultNode.StartupCost
	resultNode.RowsExamined = work.examined
	resultNode.Details["processed_outer_bindings"] = work.bindings
	if full.CostRows == 0 {
		resultNode.CostRows = 0
	}
	recordCompetingCostLowerBound(resultNode, original)
	estimate.Root = resultNode
	estimate.Confidence = minFloat(estimate.Confidence, 0.65)
	estimate.Warnings = innerScope.ApplyPlanDetailsAndWarnings(resultNode, prefix, estimate.Warnings)
	finalizePlanEstimate(estimate)
}

// compareParameterizedExistenceForJoins evaluates pipelined parameterized EXISTS
// chains over every Pareto-frontier multi-table join candidate, allowing ordered
// joins to eliminate PlanSort and apply LIMIT early-stop when safe.
func (b *InternalWhatIfBackend) compareParameterizedExistenceForJoins(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions, joinCandidates []*joinMemoEntry, estimate *QueryPlanEstimate) {
	if query == nil || len(query.Tables) < 2 || estimate == nil || !estimate.Valid || estimate.Root == nil {
		return
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.GroupBy != nil || stmt.Having != nil || stmt.Distinct || stmt.LockInfo != nil ||
		len(query.Windows) > 0 || queryAggregateCount(query) > 0 {
		return
	}
	whereSubs, ok := collectAllPositiveWhereExists(query, stmt)
	if !ok {
		return
	}
	probes, combined, truncated := b.buildParameterizedExistenceChain(query, whereSubs, design, options)
	if combined == nil {
		if truncated {
			estimate.SearchTruncated = true
			estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, existenceProbeDepthTruncatedWarning))
		}
		return
	}
	original := estimate.Root
	hasOrderBy := stmt.OrderBy != nil && len(stmt.OrderBy.Items) > 0
	var count, offset int64
	hasLimit := false
	if limit := logicalQueryLimit(query.Statement); limit != nil {
		var countOK, offsetOK bool
		count, countOK = integerExprValue(limit.Count)
		offset, offsetOK = integerExprValue(limit.Offset)
		hasLimit = countOK && offsetOK && count >= 0 && offset >= 0
	}
	fullOutputRows := original.OutputRows
	if hasLimit && original.Operator == PlanLimit && len(original.Children) == 1 && original.Children[0] != nil {
		fullOutputRows = original.Children[0].OutputRows
	}
	excludeSelectSubquerySort := orderByUsesSelectSubqueryAlias(query.Statement)

	var bestRoot *PlanNode
	var bestConfidence float64
	var bestWarnings []string
	var bestEarlyStopped bool
	for _, entry := range joinCandidates {
		if entry == nil || entry.plan == nil || !entry.plan.Pipeline {
			continue
		}
		joinPlan := entry.plan
		ordered := true
		if hasOrderBy {
			joinPlan, ordered = orderedJoinPlan(query, joinPlan, design, options)
		}
		full := buildChainedFirstMatchNode(joinPlan, probes, 0, false, fullOutputRows, query)
		cand := full
		if hasOrderBy && !ordered {
			sortCost := b.estimatePostWhereSortCost(query, full, options, excludeSelectSubquerySort, hasLimit, count, offset)
			cand = wrapPlanNode(full, PlanSort, sortCost, full.OutputRows, true)
		}
		earlyStopped := false
		if hasLimit {
			if cand == full && count > 0 && !queryCalculatesFoundRows(query) {
				work := costExistencePrefixFromNode(joinPlan, combined, limitRequiredRows(count, offset))
				limited := buildLimitPlanWithCostPolicy(full, count, offset, false, false)
				limited.TotalCost = work.total
				limited.StartupCost = math.Min(full.StartupCost, work.total)
				limited.RunCost = math.Max(work.total-limited.StartupCost, 0)
				limited.RowsExamined = work.examined
				limited.Details["processed_outer_bindings"] = work.bindings
				if full.CostRows == 0 {
					limited.CostRows = 0
				}
				cand = limited
				earlyStopped = work.bindings < planCostRows(joinPlan)
			} else {
				cand = applyPostWhereLimit(query, cand, count, offset, options)
			}
		}
		candConfidence := minFloat(estimate.Confidence, entry.confidence, 0.65)
		candWarnings := entry.warnings
		if entry.sharedCTE != nil && entry.sharedCTE.producer != nil && entry.sharedCTE.cte != nil {
			cand = b.wrapSharedCTEMaterialization(cand, entry.sharedCTE.producer, entry.sharedCTE.cte)
			candConfidence = minFloat(candConfidence, entry.sharedCTE.producer.Confidence)
			candWarnings = uniqueCostStrings(append(append([]string(nil), candWarnings...), entry.sharedCTE.producer.Warnings...))
		}
		if bestRoot == nil || cand.TotalCost < bestRoot.TotalCost {
			bestRoot = cand
			bestConfidence = candConfidence
			bestWarnings = candWarnings
			bestEarlyStopped = earlyStopped
		}
	}
	if bestRoot == nil || bestRoot.TotalCost >= original.TotalCost {
		if bestRoot != nil {
			recordCompetingCostLowerBound(original, bestRoot)
		}
		return
	}
	recordCompetingCostLowerBound(bestRoot, original)
	estimate.Root = bestRoot
	estimate.Confidence = bestConfidence
	estimate.Warnings = append(estimate.Warnings, bestWarnings...)
	if bestEarlyStopped {
		estimate.Warnings = append(estimate.Warnings, parameterizedExistenceWarning)
	}
	estimate.Warnings = uniqueCostStrings(estimate.Warnings)
	finalizePlanEstimate(estimate)
}

func (b *InternalWhatIfBackend) orderedExistenceDriver(query *LogicalQuery, design *PhysicalDesign, options OptimizeOptions) (existenceDriver, bool) {
	table := query.Tables[0]
	info := b.tableInfoForLogical(table)
	if info == nil || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") || len(info.Meta.Partitions) != 0 {
		return existenceDriver{}, false
	}
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeOrderBy, options.PlanConstraints)
	if err != nil {
		return existenceDriver{}, false
	}
	driver := existenceDriver{table: table, info: info, design: design, options: options,
		indexes: resolved.Indexes, fixed: fixedOrderColumns(table.Node, info)}

	return driver, true
}
