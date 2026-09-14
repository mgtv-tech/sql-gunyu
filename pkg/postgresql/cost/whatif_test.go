package cost

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

func TestWholeQueryInternalWhatIfGolden(t *testing.T) {
	request := canonicalRequest()
	got := EvaluateInternal(request)
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "whole_query.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotJSON, wantJSON any
	if err := json.Unmarshal(encoded, &gotJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Fatalf("whole-query golden mismatch\nwant:\n%s\ngot:\n%s", want, encoded)
	}
}

func TestModelIdentityMismatchIsNotComparable(t *testing.T) {
	left := canonicalRequest().Identity
	right := left
	right.PlannerSettingsDigest = "different"
	if err := ComparePlanningIdentities(left, right); err == nil {
		t.Fatal("planner setting mismatch was compared")
	}
	right = left
	right.SnapshotDigest = "different"
	if err := ComparePlanningIdentities(left, right); err == nil {
		t.Fatal("catalog/statistics mismatch was compared")
	}
}

func TestCandidateDesignIsIndependentOfCurrentPredicateSelectivity(t *testing.T) {
	selective := canonicalRequest()
	unselective := canonicalRequest()
	selective.Plan.Root.PlanRows = 1
	unselective.Plan.Root.PlanRows = 5000
	left := EvaluateInternal(selective)
	right := EvaluateInternal(unselective)
	if len(left.Candidates) != 1 || len(right.Candidates) != 1 || left.Candidates[0].ID != right.Candidates[0].ID || left.Candidates[0].Design != right.Candidates[0].Design {
		t.Fatalf("predicate selectivity changed persistent design\nleft=%#v\nright=%#v", left.Candidates, right.Candidates)
	}
	if left.Candidates[0].Estimate.Cost == right.Candidates[0].Estimate.Cost {
		t.Fatal("current selectivity should still influence instance benefit estimation")
	}
}

func TestCandidateRankingStableAndBounded(t *testing.T) {
	request := canonicalRequest()
	first := request.Candidates[0].Candidates[0]
	second := first
	second.Suggestion = &analysis.Suggestion{ID: first.Suggestion.ID, Action: first.Suggestion.Action}
	second.Design.Name = "idx_items_tenant_id_payload"
	second.Design.Keys = append(second.Design.Keys, pgoptimizer.IndexColumn{Name: "payload", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast})
	second.Design.Include = nil
	second.Suggestion.ID = "PG.INDEX." + second.Design.Name
	request.Candidates[0].Candidates = []pgoptimizer.IndexCandidate{second, first}
	request.MaxCandidates = 1
	left := EvaluateInternal(request)
	request.Candidates[0].Candidates = []pgoptimizer.IndexCandidate{first, second}
	right := EvaluateInternal(request)
	if len(left.Candidates) != 1 || !reflect.DeepEqual(left.Candidates, right.Candidates) {
		t.Fatalf("ranking depends on candidate discovery order\nleft=%#v\nright=%#v", left.Candidates, right.Candidates)
	}
}

func TestUnsupportedWholeQueryReturnsReason(t *testing.T) {
	request := canonicalRequest()
	request.Plan.Root = &pgexplain.PlanNode{NodeType: "Foreign Scan", Known: false, PlanRows: 10}
	got := EvaluateInternal(request)
	if got.Status != analysis.WhatIfNotEvaluable || got.Baseline != nil || len(got.Unsupported) == 0 || got.Unsupported[0].Code != analysis.DiagnosticNotEvaluablePlan || got.Unsupported[0].Message == "" {
		t.Fatalf("unsupported result=%#v", got)
	}
}

func TestSettingsFromPlanningContext(t *testing.T) {
	planning := pgdb.PlanningContext{PlannerSettings: []pgdb.PlannerSetting{
		{Name: "work_mem", Setting: "8192", Unit: "kB"},
		{Name: "effective_cache_size", Setting: "65536", Unit: "8kB"},
		{Name: "cpu_operator_cost", Setting: "0.004"},
		{Name: "random_page_cost", Setting: "1.25"},
		{Name: "min_parallel_index_scan_size", Setting: "1024", Unit: "kB"},
	}}
	got, err := SettingsFromPlanningContext(planning)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkMemBytes != 8*1024*1024 || got.EffectiveCachePages != 65536 || got.CPUOperatorCost != 0.004 || got.RandomPageCost != 1.25 || got.MinParallelIndexPages != 128 {
		t.Fatalf("settings=%#v", got)
	}
	bad := planning
	bad.PlannerSettings = []pgdb.PlannerSetting{{Name: "seq_page_cost", Setting: "NaN"}}
	if _, err := SettingsFromPlanningContext(bad); err == nil {
		t.Fatal("invalid planner setting was accepted")
	}
}

func canonicalRequest() InternalRequest {
	relation := &pgdb.Relation{
		OID: 42, Schema: "public", Name: "items", Pages: 100, Tuples: 10000,
		Columns:    []pgdb.Column{{Name: "tenant_id", TypeName: "int4"}, {Name: "payload", TypeName: "text"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", NDistinct: 100, AverageWidth: 4}, {Column: "payload", NDistinct: 10000, AverageWidth: 32}},
	}
	design := pgoptimizer.CandidateDesign{
		Name: "idx_items_tenant_id", Schema: "public", Table: "items", AccessMethod: pgoptimizer.AccessMethodBTree,
		Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast}}, Include: []string{"payload"},
	}
	ddl, _ := pgoptimizer.RenderCreateIndex(design)
	return InternalRequest{
		Profile: "postgresql/17/v1", ServerVersion: "17.10",
		Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1", ServerVersionNum: 170010, DatabaseOID: 7, EffectiveRoleOID: 11, SearchPathDigest: "search", RLSContextDigest: "rls", PlannerSettingsDigest: "settings", SnapshotDigest: "catalog"},
		Settings: pginternal.DefaultSettings(),
		Plan: &pgexplain.NativePlan{Version: "17.10", Root: &pgexplain.PlanNode{
			Path: "0", NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 10, PlanWidth: 32,
			Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "(tenant_id = 7)"}},
		}},
		Relations: []*pgdb.Relation{relation},
		Candidates: []pgoptimizer.RelationCandidates{{Relation: relation, Candidates: []pgoptimizer.IndexCandidate{{
			Design: design, Safe: true, Suggestion: &analysis.Suggestion{ID: "PG.INDEX.idx_items_tenant_id", Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl}},
		}}}},
	}
}

func TestRatioGuard(t *testing.T) {
	for _, value := range []float64{0, math.NaN(), math.Inf(1), -1} {
		if _, _, ok := costRatio(value, 1); ok {
			t.Fatalf("invalid baseline %v accepted", value)
		}
	}
}

func TestOverflowHasDistinctPublicReasonAndFiniteZeroValues(t *testing.T) {
	request := canonicalRequest()
	request.Settings.SeqPageCost = math.MaxFloat64
	got := EvaluateInternal(request)
	if got.Status != analysis.WhatIfNotEvaluable || got.Baseline != nil || len(got.Candidates) != 0 || len(got.Unsupported) != 1 || got.Unsupported[0].Code != analysis.DiagnosticNotEvaluableOverflow {
		t.Fatalf("overflow result=%#v", got)
	}
	if math.IsNaN(got.CostRatio) || math.IsInf(got.CostRatio, 0) || got.CostRatio != 0 || math.IsNaN(got.CostReductionPercent) || math.IsInf(got.CostReductionPercent, 0) || got.CostReductionPercent != 0 {
		t.Fatalf("overflow escaped as non-finite public values: %#v", got)
	}
}
