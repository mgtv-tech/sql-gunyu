package cost

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// ScopedObservedEvidence encapsulates a validated OrderedProbeProfile behind
// four explicit verification scopes so callers cannot accidentally reuse
// physical lookup counts across incompatible candidate indexes while preserving
// cross-strategy reuse of logical census counts:
//
//  1. LogicalHits()             — surviving outer row/binding totals
//  2. OrderedOuterPrefix(...)   — outer prefix rank & contiguity work
//  3. MeasuredInnerWork(...)    — inner witness-order check & model fallback
//  4. MaterializeBuildCounts(...) — validated 2/3-level inner build counts
type ScopedObservedEvidence struct {
	backend *InternalWhatIfBackend
	query   *LogicalQuery
	options OptimizeOptions
	chain   []*LogicalQuery
	profile *OrderedProbeProfile
}

// scopedObservedEvidence validates any OrderedProbeProfile attached to b.DBCtx
// against query and the current planning snapshot, returning nil when absent or
// mismatched.
func (b *InternalWhatIfBackend) scopedObservedEvidence(query *LogicalQuery, options OptimizeOptions) *ScopedObservedEvidence {
	p := b.observedNestedPopulation(query, options)
	if p == nil {
		return nil
	}
	return &ScopedObservedEvidence{
		backend: b,
		query:   query,
		options: options,
		chain:   existsLinearChain(query, options),
		profile: p,
	}
}

func (b *InternalWhatIfBackend) scopedObservedEvidenceFromProfile(query *LogicalQuery, options OptimizeOptions, p *OrderedProbeProfile) *ScopedObservedEvidence {
	if p == nil {
		return nil
	}
	return &ScopedObservedEvidence{
		backend: b,
		query:   query,
		options: options,
		chain:   existsLinearChain(query, options),
		profile: p,
	}
}

// Scope 1: LogicalHits returns the complete observed surviving outer hits and
// outer bindings. These logical counts are invariant across all legal semijoin
// strategies and all candidate indexes.
func (e *ScopedObservedEvidence) LogicalHits() (hits, bindings int64) {
	if e == nil || e.profile == nil {
		return 0, 0
	}
	return e.profile.Full.Hits, e.profile.Full.Bindings
}

func (e *ScopedObservedEvidence) FullCounts() ProbeWorkCounts {
	if e == nil || e.profile == nil {
		return ProbeWorkCounts{}
	}
	return e.profile.Full
}

func (e *ScopedObservedEvidence) IsEmpty() bool {
	return e != nil && e.profile != nil && e.profile.Full.Bindings == 0
}

func (e *ScopedObservedEvidence) Levels() int {
	if e == nil || e.profile == nil {
		return 0
	}
	return len(e.profile.Levels)
}

func (e *ScopedObservedEvidence) OuterFilters() []ProbeFilter {
	if e == nil || e.profile == nil || len(e.profile.Levels) == 0 {
		return nil
	}
	return e.profile.Levels[0].Filters
}

func (e *ScopedObservedEvidence) Profile() *OrderedProbeProfile {
	if e == nil {
		return nil
	}
	return e.profile
}

// ApplyLogicalHits overwrites a legal driver's surviving outer output/cost rows
// with the exact full logical census hit count.
func (e *ScopedObservedEvidence) ApplyLogicalHits(plan *PlanNode) {
	if e == nil || e.profile == nil || plan == nil {
		return
	}
	plan.OutputRows = e.profile.Full.Hits
	plan.CostRows = e.profile.Full.Hits
}

// observedOuterPrefixScope captures Scope 2 (outer prefix rank & ordering
// match) independent of inner lookup index structure.
type observedOuterPrefixScope struct {
	Counts       ProbeWorkCounts
	ExactRank    bool
	MeasuredWork bool
}

// Scope 2: OrderedOuterPrefix computes the outer prefix counts for LIMIT
// (or returns Full when !hasLimit), validating ORDER BY alignment against the
// recorded OuterKey and OuterDescending direction.
func (e *ScopedObservedEvidence) OrderedOuterPrefix(required int64, hasLimit bool) observedOuterPrefixScope {
	if e == nil || e.profile == nil {
		return observedOuterPrefixScope{}
	}
	if !hasLimit {
		return observedOuterPrefixScope{
			Counts:       e.profile.Full,
			ExactRank:    true,
			MeasuredWork: true,
		}
	}
	counts, exact, measured := observedOuterPrefix(e.query, e.profile, required)
	return observedOuterPrefixScope{
		Counts:       counts,
		ExactRank:    exact,
		MeasuredWork: measured,
	}
}

// PriceOuterPath prices reading bindings rows from a concrete outer access
// path, proving contiguity via driver.observedOuterRange so non-contiguous
// scans cannot claim fractional outer work.
func (e *ScopedObservedEvidence) PriceOuterPath(driver existenceDriver, path *AccessPathEstimate, bindings int64) (cost float64, rows int64, contiguous bool) {
	contiguous = driver.observedOuterRange(path, e.OuterFilters())
	cost, rows = observedOuterWork(path, contiguous, bindings)
	return cost, rows, contiguous
}

// observedInnerWorkScope captures Scope 3 (inner witness-order verification).
// When Matched is false (for example after What-If changes an inner index),
// callers automatically fall back to modeled inner probe costs and emit
// estimatedCensusLookupWarning.
type observedInnerWorkScope struct {
	Matched       bool
	Levels        int
	CostCtx       *CostContext
	MiddlePricing observedLookupPricing
	LeafPricing   observedLookupPricing
	Full          ProbeWorkCounts
}

// Scope 3: MeasuredInnerWork validates whether probe's inner indexes match the
// recorded witness traversal order under design.
func (e *ScopedObservedEvidence) MeasuredInnerWork(probe *existenceProbe, design *PhysicalDesign) observedInnerWorkScope {
	if e == nil || e.profile == nil {
		return observedInnerWorkScope{}
	}
	costCtx := e.backend.observedCostContext(e.options)
	levels := len(e.profile.Levels)
	scope := observedInnerWorkScope{
		Levels:  levels,
		CostCtx: costCtx,
		Full:    e.profile.Full,
	}
	if probe != nil && e.backend.matchesObservedNestedLookups(e.query, design, e.options, probe, e.profile) {
		scope.Matched = true
		scope.MiddlePricing, scope.LeafPricing = e.backend.observedProbePricing(e.query, probe, design, e.options, levels)
	}
	return scope
}

func (s observedInnerWorkScope) PricePrefix(path *AccessPathEstimate, contiguous bool,
	prefix observedOuterPrefixScope, fallbackProbe *existenceProbe) existencePrefixWork {
	if s.Matched && prefix.MeasuredWork {
		return observedProbeWork(path, contiguous, prefix.Counts, s.Levels, s.CostCtx, s.MiddlePricing, s.LeafPricing)
	}
	cost, read := fallbackProbe.cost, fallbackProbe.rowsRead
	if s.Matched {
		innerCost, innerRead := observedProbeInnerWork(s.Full, s.Levels, s.CostCtx, s.MiddlePricing, s.LeafPricing)
		read = float64(innerRead) / float64(s.Full.Bindings)
		cost = innerCost / float64(s.Full.Bindings)
	}
	outer, rows := observedOuterWork(path, contiguous, prefix.Counts.Bindings)
	return existencePrefixWork{
		bindings: prefix.Counts.Bindings,
		total:    outer + float64(prefix.Counts.Bindings)*cost,
		examined: clampRows(float64(rows) + float64(prefix.Counts.Bindings)*read),
	}
}

func (s observedInnerWorkScope) BuildInnerPlan(probe *existenceProbe) *PlanNode {
	if s.Matched {
		return probe.observedPlan(s.Full, s.Levels, s.CostCtx, s.MiddlePricing, s.LeafPricing)
	}
	return probe.plan()
}

func (s observedInnerWorkScope) FullRowsExamined(outerNode *PlanNode, path *AccessPathEstimate,
	contiguous bool, probe *existenceProbe) int64 {
	if s.Matched {
		return observedProbeWork(path, contiguous, s.Full, s.Levels, s.CostCtx, s.MiddlePricing, s.LeafPricing).examined
	}
	return clampRows(float64(outerNode.RowsExamined) + float64(s.Full.Bindings)*probe.rowsRead)
}

func (s observedInnerWorkScope) ApplyPlanDetailsAndWarnings(resultNode *PlanNode,
	prefix observedOuterPrefixScope, existingWarnings []string) []string {
	warnings := withoutCensusPlanWarnings(existingWarnings)
	if prefix.ExactRank {
		resultNode.Details["observed_prefix_hits"] = prefix.Counts.Hits
	} else {
		warnings = append(warnings, estimatedCensusPrefixWarning)
	}
	if !s.Matched {
		warnings = append(warnings, estimatedCensusLookupWarning)
	} else if prefix.MeasuredWork {
		resultNode.Details["observed_middle_misses"] = prefix.Counts.MiddleMisses
		resultNode.Details["observed_leaf_probes"] = prefix.Counts.LeafProbes
		resultNode.Details["observed_leaf_misses"] = prefix.Counts.LeafProbes - prefix.Counts.Hits
	} else if prefix.ExactRank {
		warnings = append(warnings, estimatedCensusReverseWorkWarning)
	}
	return uniqueCostStrings(warnings)
}

// observedMaterializeBuild holds validated Scope 4 build metadata for
// MaterializeLookup over a 2- or 3-level positive EXISTS chain.
type observedMaterializeBuild struct {
	Counts     *MaterializeBuildCounts
	Chain      []*LogicalQuery
	MiddleSub  *LogicalSubquery
	Middle     *LogicalTable
	MiddleInfo *db.TableInfo
	LeafSub    *LogicalSubquery
	Leaf       *LogicalTable
	LeafProbe  *existenceProbe
}

// HasBuild reports whether the profile carries non-empty Scope 4 build counts.
func (e *ScopedObservedEvidence) HasBuild() bool {
	return e != nil && e.profile != nil && e.profile.Build != nil && e.profile.Full.Bindings > 0
}

// Scope 4 (MaterializeLookup): MaterializeBuildCounts validates 2/3-level
// chain eligibility, reverse uniqueness, deterministic local predicates, and
// leaf index lookup matching before exposing profile.Build.
func (e *ScopedObservedEvidence) MaterializeBuildCounts(driver existenceDriver) (*observedMaterializeBuild, bool) {
	if !e.HasBuild() {
		return nil, false
	}
	chain := e.chain
	p := e.profile
	if len(p.Levels) != len(chain) || (len(chain) != 2 && len(chain) != 3) {
		return nil, false
	}
	b := e.backend
	middleSub := chain[0].Subqueries[0]
	if !b.allowsExistsStrategy(chain[0], middleSub, db.SemijoinMaterialize) {
		return nil, false
	}
	for i := 1; i < len(chain)-1; i++ {
		if !b.allowsExistsStrategy(chain[i], chain[i].Subqueries[0], 0) {
			return nil, false
		}
	}
	middle := chain[1].Tables[0]
	middleInfo := b.tableInfoForLogical(middle)
	_, _, unique := nestedDriverReversePredicates(middleSub, driver.table, middle, driver.info, middleInfo)
	if !unique {
		return nil, false
	}
	var parent *LogicalTable
	for i, block := range chain {
		tbl := block.Tables[0]
		info := b.tableInfoForLogical(tbl)
		var nested parser.ExprNode
		if i < len(chain)-1 {
			nested = block.Subqueries[0].PredicateExpr
		}
		if _, ok := nestedDriverLocalChecksWithRedundant(tbl, info, block.Statement.(*parser.SelectStmt), nested, parent, block.redundantExistsExprs); !ok {
			return nil, false
		}
		parent = tbl
	}
	out := &observedMaterializeBuild{
		Counts:     p.Build,
		Chain:      chain,
		MiddleSub:  middleSub,
		Middle:     middle,
		MiddleInfo: middleInfo,
	}
	if len(chain) == 3 {
		leafSub := chain[1].Subqueries[0]
		leaf := chain[2].Tables[0]
		leafInfo := b.tableInfoForLogical(leaf)
		probe := b.buildExistenceProbe(leafSub, middle, driver.design, driver.options, 1)
		if probe == nil || !matchesObservedLookup(leaf, leafInfo, p.Levels[2], probe.lookup, driver.design, driver.options, nil, false) {
			return nil, false
		}
		out.LeafSub = leafSub
		out.Leaf = leaf
		out.LeafProbe = probe
	}
	return out, true
}

// Scope 4 (Intermediate nested driver): NestedDriverBuild validates whether
// same-snapshot Build counts can bound leaf probes for intermediate driver d=1
// in a 3-level chain.
func (e *ScopedObservedEvidence) NestedDriverBuild(nest []semiJoinRelation, driverIdx int,
	driverRowsExamined int64, downProbe *existenceProbe, design *PhysicalDesign) (*MaterializeBuildCounts, bool) {
	if e == nil || e.profile == nil || len(e.profile.Levels) != len(nest) {
		return nil, false
	}
	p := e.profile
	if p.Build == nil || len(nest) != 3 || driverIdx != 1 || p.Build.EligibleRows <= 0 ||
		p.Build.EligibleRows > driverRowsExamined || downProbe == nil {
		return nil, false
	}
	if !matchesObservedLookup(nest[2].table, nest[2].info, p.Levels[2], downProbe.lookup, design, e.options, nil, false) {
		return nil, false
	}
	return p.Build, true
}

// FinishDependent prices a dependent WHERE subquery plan using Scope 1
// (LogicalHits) and Scope 2 (OrderedOuterPrefix) while cleanly emitting
// estimatedCensusLookupWarning since inner lookups are unmeasured.
func (e *ScopedObservedEvidence) FinishDependent(plan *PlanNode, design *PhysicalDesign) (*PlanNode, []string) {
	return e.backend.finishObservedDependent(e.query, plan, design, e.options, e.profile)
}

// CompareEmptyOuter prices the degenerate Full.Bindings == 0 case via Scope 1/2.
func (e *ScopedObservedEvidence) CompareEmptyOuter(paths []*AccessPathEstimate, driver existenceDriver, estimate *QueryPlanEstimate) {
	e.backend.compareEmptyOuterExistence(e.query, paths, driver, e.OuterFilters(), estimate)
}
