package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func searchDecisionCandidates() (*globalIndexCandidate, *globalIndexCandidate) {
	a := &globalIndexCandidate{SuggestionID: "A", IssueID: "IA", Relation: tableKey("items"), Database: "test", Table: "items", Columns: []string{"a"}, Index: db.NewVirtualIndex("items", "idx_a", []string{"a"}, &db.IndexStats{})}
	b := &globalIndexCandidate{SuggestionID: "B", IssueID: "IB", Relation: tableKey("items"), Database: "test", Table: "items", Columns: []string{"b"}, Index: db.NewVirtualIndex("items", "idx_b", []string{"b"}, &db.IndexStats{})}
	return a, b
}
func TestIndependentEvidenceSurvivesUnusedCombination(t *testing.T) {
	a, b := searchDecisionCandidates()
	r := globalSearchResult{}
	recordGlobalCandidateSearchEvaluations(&r, []*globalIndexCandidate{a}, &cost.QueryPlanEstimate{Valid: true, TotalCost: 600, UsedIndexes: []cost.IndexRef{{Relation: a.Relation, Table: a.Table, Name: a.Index.Name}}}, true, "A")
	recordGlobalCandidateSearchEvaluations(&r, []*globalIndexCandidate{a, b}, &cost.QueryPlanEstimate{Valid: true, TotalCost: 400, UsedIndexes: []cost.IndexRef{{Relation: b.Relation, Table: b.Table, Name: b.Index.Name}}}, true, "AB")
	e := r.CandidateEvaluations[0]
	if e.DesignFingerprint != "A" || !e.Used || e.Plan.TotalCost != 600 {
		t.Fatalf("independent evidence overwritten: %+v", e)
	}
}

type searchDecisionBackend struct {
	calls   int
	invalid bool
	synergy bool
}

func (b *searchDecisionBackend) Optimize(_ context.Context, _ *cost.LogicalQuery, d *cost.PhysicalDesign, _ cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
	b.calls++
	p := &cost.QueryPlanEstimate{Valid: !b.invalid, TotalCost: 1000}
	td := d.Tables[tableKey("items")]
	if td == nil {
		return p, nil
	}
	if b.synergy && len(td.AddedIndexes) < 2 {
		return p, nil
	}
	for _, idx := range td.AddedIndexes {
		value := 600.0
		if idx.Name == "idx_b" {
			value = 400
		}
		if value < p.TotalCost {
			p.TotalCost = value
			p.UsedIndexes = []cost.IndexRef{{Relation: tableKey("items"), Table: "items", Name: idx.Name}}
		}
	}
	return p, nil
}
func (b *searchDecisionBackend) Name() string { return "fixture" }
func TestBoundedSearchDecisions(t *testing.T) {
	for _, greedy := range []bool{false, true} {
		for _, invalid := range []bool{false, true} {
			a, b := searchDecisionCandidates()
			backend := &searchDecisionBackend{invalid: invalid}
			config := DefaultOptimizationConfig()
			config.MaxGlobalDesigns = 1
			if greedy {
				config.MaxGlobalCandidates = 1
			}
			groups := []globalCandidateGroup{{IssueID: "IA", Candidates: []*globalIndexCandidate{a}}, {IssueID: "IB", Candidates: []*globalIndexCandidate{b}}}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, config, before)
			if backend.calls != 1 || r.SearchSummary.DesignsAttempted != 1 || !r.SearchSummary.Truncated || len(r.CandidateEvaluations) != 1 {
				t.Fatalf("budget not enforced: calls=%d result=%+v", backend.calls, r.SearchSummary)
			}
			records := buildCandidateDecisionRecords(&AnalyzeContext{}, nil, &WhatIfEvaluation{Status: StatusEvaluatedBaselineBest}, candidateOutcomeState{Groups: groups, Search: &r}, nil)
			if records[1].DecisionCode != "SEARCH_INCOMPLETE" || records[1].IndependentEvaluation.Status != "NOT_EVALUATED" {
				t.Fatalf("unsearched candidate claimed evaluated: %+v", records[1])
			}
			if invalid && (records[0].DecisionCode != "EVALUATION_FAILED" || records[0].IndependentEvaluation.Plan != nil) {
				t.Fatalf("invalid attempt claimed benefit: %+v", records[0])
			}
		}
	}
}
func TestCombinationEligibilityAndExactActionSet(t *testing.T) {
	a, b := searchDecisionCandidates()
	backend := &searchDecisionBackend{synergy: true}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, []globalCandidateGroup{{IssueID: "IA", Candidates: []*globalIndexCandidate{a}}, {IssueID: "IB", Candidates: []*globalIndexCandidate{b}}}, DefaultOptimizationConfig(), &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
	if r.BestPlan.TotalCost != 400 || len(r.BestDesign) != 2 || backend.calls != 3 {
		t.Fatalf("no standalone benefit incorrectly vetoed combination: %+v", r)
	}
	if r.CandidateEvaluations[0].Independent.Plan.TotalCost != 1000 || r.CandidateEvaluations[1].BestUsed.Plan.TotalCost != 400 {
		t.Fatal("independent and used-combination evidence mixed")
	}
	s := scenarioEvidence(nil, r.CandidateEvaluations[1].BestUsed)
	if len(s.Actions) != 2 || len(s.UsedCandidateIDs) != 1 || s.UsedCandidateIDs[0] != "B" {
		t.Fatalf("exact action set or usage lost: %+v", s)
	}
}
func TestQualifiedUsageAndOccurrenceProvenance(t *testing.T) {
	a, _ := searchDecisionCandidates()
	a.TableAlias = "left_items"
	a.QueryBlockID = 2
	foreign := a.Relation
	foreign.Database = "other"
	if globalCandidateUsedByPlan(a, &cost.QueryPlanEstimate{UsedIndexes: []cost.IndexRef{{Relation: foreign, Table: a.Table, Name: a.Index.Name}}}) {
		t.Fatal("same-named index from another schema matched")
	}
	if globalCandidateUsedByPlan(a, &cost.QueryPlanEstimate{UsedIndexes: []cost.IndexRef{{Table: a.Table, Name: a.Index.Name}}}) {
		t.Fatal("unqualified usage was guessed")
	}
	plan := &cost.QueryPlanEstimate{Valid: true, TotalCost: 50, UsedIndexes: []cost.IndexRef{{Relation: a.Relation, Table: a.Table, Name: a.Index.Name}}}
	r := globalSearchResult{}
	recordGlobalCandidateSearchEvaluations(&r, []*globalIndexCandidate{a}, plan, true, "A")
	s := scenarioEvidence(nil, r.CandidateEvaluations[0].Independent)
	if s.Actions[0].Database != "test" || s.Actions[0].TableAlias != "left_items" || s.Actions[0].QueryBlockID != 2 || len(s.UsedCandidateIDs) != 1 {
		t.Fatalf("provenance was lost: %+v", s)
	}
}
func TestCancellationAndDeterminism(t *testing.T) {
	a, b := searchDecisionCandidates()
	groups := []globalCandidateGroup{{IssueID: "IB", Candidates: []*globalIndexCandidate{b}}, {IssueID: "IA", Candidates: []*globalIndexCandidate{a}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	backend := &searchDecisionBackend{}
	r := searchBestGlobalDesign(ctx, backend, nil, cost.NewPhysicalDesign(nil), nil, groups, DefaultOptimizationConfig(), &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
	if backend.calls != 0 || !r.SearchSummary.Truncated {
		t.Fatal("cancelled search performed work")
	}
	r = searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, DefaultOptimizationConfig(), &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
	if len(r.Selected) != 1 || r.Selected[0] != b || r.CandidateEvaluations[0].Candidate != a {
		t.Fatal("input order changed search result or independent evaluation order")
	}
}
func TestAdmissionIgnoresDeprecatedDistinctness(t *testing.T) {
	for _, threshold := range []float64{0, .05, .9} {
		for _, predicate := range []string{"status = 1", "status IN (1, 2)", "status = 9"} {
			info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 2, "id": 100000})
			ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE "+predicate, map[string]*db.TableInfo{"orders": info})
			ctx.OptimizationConfig.MinColumnSelectivity = threshold
			pt := ctx.VTable.AllPhysicalTables()[0]
			cc, warnings := classifyColumnsFromConjunct(pt.WhereDNF.Conjuncts[0], pt, info, "orders", "en", nil, ctx.OptimizationConfig)
			if len(cc.eqCols)+len(cc.inCols) != 1 || len(warnings) != 0 {
				t.Fatalf("NDV veto survived threshold %g: %+v", threshold, cc)
			}
			if _, err := ctx.OptimizationConfig.Resolve(); err != nil {
				t.Fatal(err)
			}
		}
	}
	// An omitted configuration remains parseable and does not reactivate the admission veto.
	if _, err := (OptimizationConfig{}).Resolve(); err != nil {
		t.Fatal(err)
	}
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 100000, "id": 100000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders", map[string]*db.TableInfo{"orders": info})
	result := evaluateIssueSuggestions(ctx, []*Issue{{ID: "I", Suggestions: []*Suggestion{{ID: "S", Table: "orders", IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}}}}}})
	if result == nil || len(result.SelectedSuggestions) != 0 || result.CandidateOutcome.Counts.CandidatesEvaluated != 1 {
		t.Fatalf("high NDV alone produced a recommendation: %+v", result)
	}
}
func TestDerivedProducerAccountingIsNotRecommendationEvidence(t *testing.T) {
	plan := &cost.QueryPlanEstimate{Valid: true, Root: &cost.PlanNode{Details: map[string]any{"cost_accounting": "MYSQL_ROOT_EXCLUDES_DERIVED_PRODUCER"}}}
	if !unsupportedRecommendationScope(plan) {
		t.Fatal("excluded producer work must not qualify as whole-query evidence")
	}
}
func TestCompactUsagePreservesQueryBlocks(t *testing.T) {
	a, _ := searchDecisionCandidates()
	root := &cost.PlanNode{Operator: cost.PlanUnionDistinct}
	for _, block := range []int{2, 3} {
		root.Children = append(root.Children, &cost.PlanNode{Operator: cost.PlanIndexScan, Details: map[string]any{"database": "test", "table": "items", "alias": "i", "query_block_id": block, "index_used": "idx_a"}})
	}
	plan := &cost.QueryPlanEstimate{Valid: true, TotalCost: 100, Root: root, UsedIndexes: []cost.IndexRef{{Relation: a.Relation, Table: "items", Name: "idx_a"}}}
	r := globalSearchResult{}
	recordGlobalCandidateSearchEvaluations(&r, []*globalIndexCandidate{a}, plan, true, "two-blocks")
	e := r.CandidateEvaluations[0]
	if e.Plan.Root != nil || len(e.Snapshot.Accesses) != 2 || e.Snapshot.Accesses[0].QueryBlockID != 2 || e.Snapshot.Accesses[1].QueryBlockID != 3 || e.Snapshot.Accesses[0].PlanPath == e.Snapshot.Accesses[1].PlanPath {
		t.Fatalf("compact evidence collapsed occurrences: %+v", e.Snapshot.Accesses)
	}
}
