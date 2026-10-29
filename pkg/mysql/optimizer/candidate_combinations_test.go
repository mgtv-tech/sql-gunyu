package optimizer

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
)

func TestSameIssueComplementaryDesign(t *testing.T) {
	for _, limit := range []int{8, 1} {
		a, b := searchDecisionCandidates()
		b.IssueID = a.IssueID
		backend := &searchDecisionBackend{synergy: true}
		config := DefaultOptimizationConfig()
		config.MaxGlobalCandidates = limit
		r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil,
			[]globalCandidateGroup{{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a, b}}}, config, &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
		if r.BestPlan.TotalCost != 400 || len(r.BestDesign) != 2 || backend.calls != 3 {
			t.Fatalf("compatible same-issue pair was excluded (limit %d): calls=%d design=%d cost=%g", limit, backend.calls, len(r.BestDesign), r.BestPlan.TotalCost)
		}
	}
}
func TestActualORIndexesShareDiagnostic(t *testing.T) {
	pt, ctx, info := buildORIndexMergeContext(t, "SELECT * FROM users WHERE no_index_col_a = 123 OR no_index_col_b = 23")
	issues := indexIssuesAfterDedup(t, ctx, pt, info)
	if len(issues) != 2 {
		t.Fatalf("expected two branch candidates, got %d", len(issues))
	}
	shared := *issues[0]
	shared.Suggestions = append(append([]*Suggestion(nil), issues[0].Suggestions...), issues[1].Suggestions...)
	result := computeWhatIfEvaluation(ctx, []*Issue{&shared})
	if result.Status != StatusEvaluatedImproved || len(result.UsedSuggestedIndexes) != 2 || len(result.SelectedSuggestions) != 2 {
		t.Fatalf("real model excluded same-diagnostic OR combination: %+v", result)
	}
	if result.Candidate.OutputRows != result.Baseline.OutputRows || result.Candidate.RowsExamined >= result.Baseline.RowsExamined || result.Candidate.TotalCost >= result.Baseline.TotalCost {
		t.Fatal("combined design changed semantics or failed to reduce modeled work")
	}
}
func TestMergedSourcesAndPublicRoundTrip(t *testing.T) {
	ctx := unionDesignContext(t)
	var issues []*Issue
	for _, pt := range ctx.VTable.AllPhysicalTables() {
		if pt.GetRealNameL() != "order_items" {
			continue
		}
		issue := &Issue{ID: fmt.Sprintf("I%d", pt.QueryBlockID), Rule: "join", Type: IssueJoinNoIndex, Table: "order_items", Columns: []string{"sku_id"}, Clause: "JOIN"}
		bindIssuesToVirtualTable([]*Issue{issue}, pt)
		annotateJoinIssueIdentity(pt, []*Issue{issue})
		issue.Suggestions = simpleIndexSuggestion(ctx, "order_items", issue)
		issue.Suggestions[0].ID = fmt.Sprintf("S%d", pt.QueryBlockID)
		issues = append(issues, issue)
	}
	if len(issues) != 2 {
		t.Fatalf("expected two branch occurrences, got %d", len(issues))
	}
	groups, _, _ := collectGlobalIndexCandidates(ctx, issues, nil)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 {
		t.Fatalf("equivalent physical candidates not merged: %+v", groups)
	}
	candidate := groups[0].Candidates[0]
	if len(candidate.Sources) != 2 {
		t.Fatalf("sources lost: %+v", candidate.Sources)
	}
	for _, source := range candidate.Sources {
		if source.TableAlias != "i" || source.QueryBlockID == 0 || len(source.Predicates) < 2 {
			t.Fatalf("occurrence or predicates lost: %+v", source)
		}
		found := false
		for _, predicate := range source.Predicates {
			found = found || predicate.expr != nil
		}
		if !found {
			t.Fatal("source lost original bound predicate nodes")
		}
	}
	cloned := cloneCandidateSources(candidate.Sources)
	cloned[0].Predicates[0].Location = "changed"
	if candidate.Sources[0].Predicates[0].Location == "changed" {
		t.Fatal("source copies share mutable predicate metadata")
	}
	reversed, _, _ := collectGlobalIndexCandidates(ctx, []*Issue{issues[1], issues[0]}, nil)
	x, _ := json.Marshal(candidate.Sources)
	y, _ := json.Marshal(reversed[0].Candidates[0].Sources)
	if string(x) != string(y) || candidate.SuggestionID != reversed[0].Candidates[0].SuggestionID {
		t.Fatal("merge depends on input order")
	}
	w := computeWhatIfEvaluation(ctx, issues)
	if w.Status != StatusEvaluatedImproved || len(w.CandidateOutcome.Candidates) != 1 || len(w.CandidateOutcome.Candidates[0].Sources) != 2 {
		t.Fatalf("merged evidence or complete accounting lost: %+v", w.CandidateOutcome)
	}
	if w.Model.Version != cost.RecommendationModelVersion || w.Baseline.OutputRows != 1 || w.Candidate.OutputRows != 1 {
		t.Fatal("recommendation lost its accounting revision or scalar output semantics")
	}
	retainWhatIfSelectedIndexSuggestions(issues, w)
	facts := &OptimizeResult{SQL: ctx.SQL, Database: "test", Language: "en", Issues: issues, WhatIf: w, TablesAnalyzed: []RelationRef{{Database: "test", Table: "orders"}, {Database: "test", Table: "order_items"}}}
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	var restored OptimizeResult
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	report := BuildPublicReport(&restored, analysis.AnalysisContext{Language: "en"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 1 || len(report.Assessment.Candidates[0].IssueIDs) != 2 || len(report.Assessment.Candidates[0].Targets) != 2 {
		t.Fatalf("public merge lost source references: %+v", report.Assessment.Candidates)
	}
	if len(report.Recommendations) != 1 {
		t.Fatal("complete producer accounting did not preserve the merged recommendation")
	}
}
func TestCombinationLegalityAndBudget(t *testing.T) {
	for _, greedy := range []bool{false, true} {
		for _, limit := range []int{1, 2, 3} {
			a, b := searchDecisionCandidates()
			a.IssueID = "shared"
			b.IssueID = "shared"
			config := DefaultOptimizationConfig()
			config.MaxGlobalDesigns = limit
			if greedy {
				config.MaxGlobalCandidates = 1
			}
			backend := &searchDecisionBackend{synergy: true}
			groups := []globalCandidateGroup{{IssueID: "shared", Candidates: []*globalIndexCandidate{b, a}}}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, config, &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
			if backend.calls != limit || r.SearchSummary.Truncated != (limit < 3) {
				t.Fatalf("budget accounting differs: %+v calls=%d", r.SearchSummary, backend.calls)
			}
			if limit == 3 && r.BestPlan.TotalCost != 400 {
				t.Fatal("pair seed was not evaluated")
			}
		}
	}
	a, b := searchDecisionCandidates()
	b.Index.Name = a.Index.Name
	if globalCandidatesCompatible([]*globalIndexCandidate{a}, b) {
		t.Fatal("conflicting index names admitted")
	}
	b.Index.Name = "other"
	b.Columns = append([]string(nil), a.Columns...)
	if globalCandidatesCompatible([]*globalIndexCandidate{a}, b) {
		t.Fatal("duplicate physical actions admitted twice")
	}
	a, b = searchDecisionCandidates()
	config := DefaultOptimizationConfig()
	config.MaxNewIndexesPerTable = 1
	backend := &searchDecisionBackend{synergy: true}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, []globalCandidateGroup{{Candidates: []*globalIndexCandidate{a, b}}}, config, &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000})
	if backend.calls != 2 || r.BestPlan.TotalCost != 1000 {
		t.Fatal("per-table index bound bypassed")
	}
}
func TestPatternLiteralAndPredicateOrderIndependence(t *testing.T) {
	var expected []string
	for _, sql := range []string{
		"SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.a=1 AND i.b>5 AND i.b<20",
		"SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.b<900 AND i.a=99 AND i.b>70",
	} {
		info := globalCostTableInfo("items", 100000, map[string]int64{"id": 100000, "order_id": 1000, "a": 100, "b": 100})
		ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"items": info, "orders": globalCostTableInfo("orders", 10000, map[string]int64{"id": 10000})})
		var shapes []string
		for _, pt := range ctx.VTable.AllPhysicalTables() {
			if pt.GetRealNameL() == "items" {
				candidates, _ := candidateIndexesForConjuncts(&AdvisorContext{AnalyzeContext: ctx}, pt, info, pt.WhereDNF.Conjuncts, nil)
				for _, c := range candidates {
					shapes = append(shapes, strings.Join(c.columnNames, ","))
				}
			}
		}
		sort.Strings(shapes)
		if len(shapes) == 0 || len(shapes) > 22 {
			t.Fatalf("unexpected bounded candidate count %d", len(shapes))
		}
		if expected == nil {
			expected = shapes
		} else if !reflect.DeepEqual(expected, shapes) {
			t.Fatalf("literals or order changed shapes: %v != %v", expected, shapes)
		}
	}
}
func TestNarrowCandidateSurvivesExistingPrefix(t *testing.T) {
	info := globalCostTableInfo("items", 100000, map[string]int64{"a": 1000, "b": 1000})
	addGlobalCostExistingIndex(info, "idx_ab", []string{"a", "b"}, 10000)
	ctx := buildGlobalCostContext(t, "SELECT a FROM items WHERE a = 1", map[string]*db.TableInfo{"items": info})
	groups, _, _ := collectGlobalIndexCandidates(ctx, []*Issue{{ID: "I", Suggestions: []*Suggestion{{ID: "S", Table: "items", IndexColumns: []string{"a"}, Actions: []*SugAction{{Type: SugCreateIndex}}}}}}, nil)
	if len(groups) != 1 {
		t.Fatal("wider existing prefix vetoed the narrow physical design")
	}
}
func TestUnknownKeyStopsFastSelectivity(t *testing.T) {
	cc := &classifiedColumns{eqCols: []indexColumn{{name: "a"}}, rangeCols: []indexColumn{{name: "c"}}}
	info := globalCostTableInfo("items", 100000, map[string]int64{"a": 100, "b": 1000, "c": 1000})
	prefix := buildCandidateIndexColumns([]string{"a"}, cc)
	gap := buildCandidateIndexColumns([]string{"a", "b", "c"}, cc)
	x := cost.FastEstimateSelectivityForCandidate(nil, prefix, info)
	y := cost.FastEstimateSelectivityForCandidate(nil, gap, info)
	if x != y {
		t.Fatalf("unconstrained key or trailing range narrowed access: %g != %g", x, y)
	}
}
func TestMotivatingCandidateMatrix(t *testing.T) {
	ctx := unionDesignContext(t)
	issues := (&JoinRule{}).Analyze(ctx).Issues
	issues = append(issues, (&TableIndexRule{}).Analyze(ctx).Issues...)
	populateIssueRelations(ctx, issues)
	issues = deduplicateIssues(issues)
	groups, _, _ := collectGlobalIndexCandidates(ctx, issues, nil)
	found := map[string]bool{}
	for _, g := range groups {
		for _, c := range g.Candidates {
			if c.Table == "order_items" {
				found[strings.Join(c.Columns, ",")] = true
			}
		}
	}
	for _, shape := range []string{"sku_id", "sku_id,price,qty", "sku_id,qty,price", "price,sku_id", "qty,price,sku_id"} {
		if !found[shape] {
			t.Errorf("missing bounded matrix alternative %s; got %v", shape, found)
		}
	}
}
func TestMergedBeneficialCandidate(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id=1", map[string]*db.TableInfo{"orders": info})
	var issues []*Issue
	for i, clause := range []string{"WHERE", "PLAN"} {
		issue := &Issue{ID: fmt.Sprintf("I%d", i), Rule: "table_index", Type: IssueFullTableScan, Table: "orders", Columns: []string{"user_id"}, Clause: clause}
		bindIssuesToVirtualTable([]*Issue{issue}, ctx.VTable.AllPhysicalTables()[0])
		issue.Suggestions = simpleIndexSuggestion(ctx, "orders", issue)
		issues = append(issues, issue)
	}
	w := computeWhatIfEvaluation(ctx, issues)
	if w.Status != StatusEvaluatedImproved || len(w.SelectedSuggestions) != 1 || len(w.CandidateOutcome.Candidates) != 1 {
		t.Fatalf("merged benefit not retained: %+v", w.CandidateOutcome)
	}
	retainWhatIfSelectedIndexSuggestions(issues, w)
	facts := &OptimizeResult{SQL: ctx.SQL, Database: "test", Language: "en", Issues: issues, WhatIf: w, TablesAnalyzed: []RelationRef{{Database: "test", Table: "orders"}}}
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	var restored OptimizeResult
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	report := BuildPublicReport(&restored, analysis.AnalysisContext{Language: "en"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 1 || len(report.Recommendations) != 1 || len(report.Assessment.Candidates[0].IssueIDs) != 2 {
		t.Fatalf("public merged recommendation duplicated or lost: %+v", report.Assessment.Candidates)
	}
	for _, issue := range report.Issues {
		if issue.Advice.Status != "RECOMMENDATION_AVAILABLE" && issue.Advice.Status != "ADVISORY_ONLY" {
			t.Fatalf("source issue lost shared advice: %+v", issue.Advice)
		}
	}
}
func TestRetainsNarrowAndCoveringAlternatives(t *testing.T) {
	info := globalCostTableInfo("items", 100000, map[string]int64{"a": 1000, "b": 1000})
	ctx := buildGlobalCostContext(t, "SELECT b FROM items WHERE a = 1", map[string]*db.TableInfo{"items": info})
	pt := ctx.VTable.AllPhysicalTables()[0]
	candidates, _ := candidateIndexesForConjuncts(&AdvisorContext{AnalyzeContext: ctx}, pt, info, pt.WhereDNF.Conjuncts, nil)
	narrow, wide := false, false
	for _, c := range candidates {
		narrow = narrow || reflect.DeepEqual(c.columnNames, []string{"a"})
		wide = wide || reflect.DeepEqual(c.columnNames, []string{"a", "b"})
	}
	if !narrow || !wide {
		t.Fatalf("narrow/covering alternatives lost: narrow=%t wide=%t", narrow, wide)
	}
	a := &candidateIndex{joinCols: "a", fastCost: 2, sourceCNFIdxs: []int{0, 2}}
	b := &candidateIndex{joinCols: "a", fastCost: 1, sourceCNFIdxs: []int{1, 2}}
	merged := deduplicateCandidatesByColumns([]*candidateIndex{a, b})
	if len(merged) != 1 || !reflect.DeepEqual(merged[0].sourceCNFIdxs, []int{0, 1, 2}) {
		t.Fatalf("local dedup lost source conjuncts: %+v", merged)
	}
}
