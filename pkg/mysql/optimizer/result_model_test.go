package optimizer

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestBuildNativeExplainBaselineSeparatesRootAndAccessCosts(t *testing.T) {
	ctx := &AnalyzeContext{
		NativeCost: &cost.QueryCost{TotalCost: 42},
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
			CostInfo: &explain.ExplainCostInfo{QueryCost: 42},
			Table: &explain.ExplainTableAccess{
				TableName:           "orders",
				AccessType:          "range",
				PossibleKeys:        []string{"idx_user"},
				RawKey:              "idx_user",
				RowsExaminedPerScan: 100,
				RowsProducedPerJoin: 5,
				Filtered:            5,
				CostInfo: &explain.ExplainCostInfo{
					ReadCost: 7, EvalCost: 2, PrefixCost: 9,
				},
			},
		}},
		DBCtx: &db.DBContext{Version: util.MySQLVersion{MySQLDBType: 1, Major: 8, Minor: 0, Patch: 45}},
	}

	baseline := buildNativeExplainBaseline(ctx)
	if baseline == nil {
		t.Fatal("baseline is nil")
	}
	if baseline.Engine != "MYSQL" || baseline.EngineVersion != "8.0.45" || baseline.QueryCost == nil || *baseline.QueryCost != 42 {
		t.Fatalf("baseline=%#v", baseline)
	}
	if len(baseline.Accesses) != 1 {
		t.Fatalf("accesses=%#v", baseline.Accesses)
	}
	access := baseline.Accesses[0]
	if access.Table != "orders" || access.IndexUsed != "idx_user" || access.ReadCost != 7 || access.RowsExamined != 100 {
		t.Fatalf("access=%#v", access)
	}
}

func TestPredictedChangeUsesScaleIndependentMetrics(t *testing.T) {
	change := predictedChange(
		ModelPlanEstimate{TotalCost: 100, RowsExamined: 1000},
		ModelPlanEstimate{TotalCost: 60, RowsExamined: 250},
	)

	if math.Abs(change.CostRatio-0.6) > 1e-9 {
		t.Fatalf("cost ratio=%v", change.CostRatio)
	}
	if math.Abs(change.CostReductionPercent-40) > 1e-9 {
		t.Fatalf("cost reduction=%v", change.CostReductionPercent)
	}
	if math.Abs(change.PredictedSpeedupRatio-(100.0/60.0)) > 1e-9 {
		t.Fatalf("speedup ratio=%v", change.PredictedSpeedupRatio)
	}
	if math.Abs(change.RowsReducedPercent-75) > 1e-9 {
		t.Fatalf("rows reduced=%v", change.RowsReducedPercent)
	}
}

func TestModelPlanEstimatePreservesMultiTableAccessOwnership(t *testing.T) {
	root := &cost.PlanNode{
		Operator: cost.PlanNestedLoopJoin,
		Children: []*cost.PlanNode{
			{
				Operator:     cost.PlanIndexScan,
				RowsExamined: 120,
				Details: map[string]any{
					"database": "shop", "table": "users", "alias": "u",
					"access_method": "range", "query_block_id": 1,
				},
				UsedIndexes: []cost.IndexRef{{Name: "idx_users_age", Table: "users"}},
			},
			{
				Operator:     cost.PlanParameterizedLookup,
				RowsExamined: 1,
				Details: map[string]any{
					"database": "shop", "table": "orders", "alias": "o",
					"access_method": "ref", "query_block_id": 1,
				},
				UsedIndexes: []cost.IndexRef{{Name: "PRIMARY", Table: "orders"}},
			},
		},
	}
	estimate := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{Root: root})
	if len(estimate.Accesses) != 2 {
		t.Fatalf("accesses = %#v, want two relation-owned accesses", estimate.Accesses)
	}
	if estimate.AccessMethod != "" || estimate.IndexUsed != "" {
		t.Fatalf("compact access = %q/%q, want empty for a multi-access plan", estimate.AccessMethod, estimate.IndexUsed)
	}
	if got := estimate.Accesses[0]; got.PhysicalTable != "users" || got.Alias != "u" || got.AccessMethod != "range" || got.IndexUsed != "idx_users_age" || got.PlanPath != "root.children[0]" {
		t.Fatalf("first access = %#v", got)
	}
	if got := estimate.Accesses[1]; got.PhysicalTable != "orders" || got.Alias != "o" || got.AccessMethod != "ref" || got.IndexUsed != "PRIMARY" || got.PlanPath != "root.children[1]" {
		t.Fatalf("second access = %#v", got)
	}
}

func TestModelPlanEstimateRecordsLooseScanLookupEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator cost.PlanOperator
		details  map[string]any
		want     bool
	}{
		{"candidate with suffix row marginal", cost.PlanLooseScan, map[string]any{"lookup_estimate_basis": "suffix_row_marginal"}, true},
		{"classic loose scan", cost.PlanLooseScan, nil, false},
		{"unrelated operator", cost.PlanSort, map[string]any{"lookup_estimate_basis": "suffix_row_marginal"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cost.PlanNode{Operator: cost.PlanNestedLoopJoin, Children: []*cost.PlanNode{
				{Operator: cost.PlanSort},
				{Operator: tc.operator, Details: tc.details},
			}}
			snapshot := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{Root: root})
			if !snapshot.NeedsSorting || snapshot.LooseScanUsesRowMarginal != tc.want {
				t.Fatalf("the plan lost its sort or lookup evidence: %+v", snapshot)
			}
		})
	}
}

func TestModelPlanEstimateRecordsFirstMatchLookupEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator cost.PlanOperator
		details  map[string]any
		want     string
	}{
		{"unconditioned ref fanout", cost.PlanFirstMatch, map[string]any{"lookup_estimate_basis": "unconditioned_ref_fanout"}, firstMatchPublicationCode},
		{"ordinary FirstMatch", cost.PlanFirstMatch, map[string]any{"strategy": "FIRST_MATCH"}, ""},
		{"ordered parameterized probe", cost.PlanFirstMatch, map[string]any{"strategy": "PARAMETERIZED_EXISTS"}, ""},
		{"unrelated lookup", cost.PlanParameterizedLookup, map[string]any{"lookup_estimate_basis": "unconditioned_ref_fanout"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cost.PlanNode{Operator: cost.PlanSemiJoin, Children: []*cost.PlanNode{
				{Operator: cost.PlanIndexScan},
				{Operator: tc.operator, Details: tc.details},
			}}
			snapshot := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{Root: root})
			if got := snapshot.lookupPublicationCode(); got != tc.want {
				t.Fatalf("lookup publication restriction = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestModelPlanEstimatePropagatesCompetingAndMaterializeCostIntervals(t *testing.T) {
	t.Run("competing_cost_lower_delta blocks candidate inside baseline interval", func(t *testing.T) {
		// Baseline picked dependent (500) over competing DuplicateWeedout [100, 650],
		// carrying competing_cost_lower_delta = 400 -> lowerBoundCost = 100.
		basePlan := &cost.QueryPlanEstimate{
			TotalCost: 500,
			Root: &cost.PlanNode{
				Operator:  cost.PlanCorrelatedSubquery,
				TotalCost: 500,
				Details:   map[string]any{"competing_cost_lower_delta": 400.0},
			},
		}
		base := modelPlanEstimateFromPlan(basePlan)
		if !base.HasCostInterval || math.Abs(base.lowerBoundCost()-100) > 1e-9 {
			t.Fatalf("baseline lower bound = %v (hasInterval=%v), want 100", base.lowerBoundCost(), base.HasCostInterval)
		}

		// Candidate cost 300 is below point estimate 500, but above baseline lower bound 100.
		wBlocked := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         base,
			Candidate:        ModelPlanEstimate{TotalCost: 300, CostLower: 300, CostUpper: 300},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 5.263},
		}
		if !wBlocked.conservativeReductionCrossesThreshold() {
			t.Fatal("candidate 300 must be blocked when baseline lower bound is 100")
		}

		// Candidate cost 80 achieves (100/80 - 1)*100 = 25% >= 5.263% conservative efficiency gain.
		wPasses := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         base,
			Candidate:        ModelPlanEstimate{TotalCost: 80, CostLower: 80, CostUpper: 80},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 5.263},
		}
		if wPasses.conservativeReductionCrossesThreshold() {
			t.Fatal("candidate 80 with 25% conservative efficiency gain should pass threshold")
		}
	})

	t.Run("subquery materialize build and limit probe intervals sum into lowerBoundCost", func(t *testing.T) {
		root := &cost.PlanNode{
			Operator:  cost.PlanLimit,
			TotalCost: 1000,
			Details: map[string]any{
				"probe_temp_cost_lower": 10.0,
				"probe_temp_cost_upper": 40.0,
			},
			Children: []*cost.PlanNode{
				{
					Operator: cost.PlanSemiJoin,
					Children: []*cost.PlanNode{
						{Operator: cost.PlanIndexScan},
						{
							Operator: cost.PlanSubqueryMaterialize,
							Details: map[string]any{
								"temp_cost_lower": 100.0,
								"temp_cost_upper": 350.0,
							},
						},
					},
				},
			},
		}
		est := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{TotalCost: 1000, Root: root})
		// Slack = (40 - 10) + (350 - 100) = 280 -> lower = 1000 - 280 = 720.
		if !est.HasCostInterval || math.Abs(est.lowerBoundCost()-720) > 1e-9 {
			t.Fatalf("materialize lower bound = %v (hasInterval=%v), want 720", est.lowerBoundCost(), est.HasCostInterval)
		}
	})

	t.Run("competing delta inside correlated subquery scales by executions", func(t *testing.T) {
		root := &cost.PlanNode{
			Operator:  cost.PlanFirstMatch,
			TotalCost: 1000,
			Details:   map[string]any{"executions": int64(5)},
			Children: []*cost.PlanNode{
				{Operator: cost.PlanTableScan},
				{
					Operator: cost.PlanCorrelatedSubquery,
					Details:  map[string]any{"competing_cost_lower_delta": 40.0},
				},
			},
		}
		est := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{TotalCost: 1000, Root: root})
		if !est.HasCostInterval || math.Abs(est.lowerBoundCost()-800) > 1e-9 {
			t.Fatalf("scaled competing lower bound = %v (hasInterval=%v), want 800", est.lowerBoundCost(), est.HasCostInterval)
		}
	})

	t.Run("flattened loose scan nested under join triggers both candidate and baseline gates", func(t *testing.T) {
		// flattenedLooseScan returns PlanNestedLoopJoin -> [PlanLooseScan, lookup].
		flattened := &cost.PlanNode{
			Operator: cost.PlanNestedLoopJoin,
			Children: []*cost.PlanNode{
				{
					Operator: cost.PlanLooseScan,
					Details: map[string]any{
						"strategy":                 "LOOSE_SCAN",
						"lookup_estimate_basis":    "suffix_row_marginal",
						"lookup_attempts_estimate": int64(25),
					},
				},
				{Operator: cost.PlanParameterizedLookup},
			},
		}
		est := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{TotalCost: 200, Root: flattened})
		if got := est.lookupPublicationCode(); got != looseScanPublicationCode {
			t.Fatalf("candidate gate = %q, want %q", got, looseScanPublicationCode)
		}
		if got := est.baselineLookupPublicationCode(); got != baselineLooseScanPublicationCode {
			t.Fatalf("baseline gate = %q, want %q", got, baselineLooseScanPublicationCode)
		}
	})
}

func TestConservativeIntervalThresholdUsesEfficiencyImprovementMetric(t *testing.T) {
	intervalPlan := func(total, lowerDelta float64) ModelPlanEstimate {
		return modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{
			TotalCost: total,
			Root: &cost.PlanNode{
				Operator:  cost.PlanCorrelatedSubquery,
				TotalCost: total,
				Details:   map[string]any{"competing_cost_lower_delta": lowerDelta},
			},
		})
	}

	t.Run("high threshold >= 100% passes when conservative efficiency gain clears threshold", func(t *testing.T) {
		// baseLower = 100000, candUpper = 10 -> efficiency gain = (100000/10 - 1)*100 = 999900% >= 100%.
		w := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         intervalPlan(120000, 20000),
			Candidate:        ModelPlanEstimate{TotalCost: 10},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 100},
		}
		if w.conservativeReductionCrossesThreshold() {
			t.Fatal("conservative efficiency gain 999900% must clear 100% threshold")
		}
	})

	t.Run("near-threshold boundary uses efficiency gain rather than cost reduction", func(t *testing.T) {
		// baseLower = 100, candUpper = 94.8:
		// efficiency gain = (100/94.8 - 1)*100 = 5.485% >= 5.26% (passes),
		// whereas cost reduction = (1 - 94.8/100)*100 = 5.20% < 5.26%.
		w := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         intervalPlan(120, 20),
			Candidate:        ModelPlanEstimate{TotalCost: 94.8},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 5.26},
		}
		if w.conservativeReductionCrossesThreshold() {
			t.Fatal("conservative efficiency gain 5.485% must clear 5.26% threshold")
		}
	})

	t.Run("counterexample below efficiency threshold is blocked", func(t *testing.T) {
		// baseLower = 200, candUpper = 101 -> efficiency gain = 98.02% < 100%.
		w := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         intervalPlan(250, 50),
			Candidate:        ModelPlanEstimate{TotalCost: 101},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 100},
		}
		if !w.conservativeReductionCrossesThreshold() {
			t.Fatal("conservative efficiency gain 98.02% must be blocked under 100% threshold")
		}
	})

	t.Run("zero candidate upper bound with positive baseline lower bound passes", func(t *testing.T) {
		w := &WhatIfEvaluation{
			Status:           StatusEvaluatedImproved,
			Baseline:         intervalPlan(120, 20),
			Candidate:        ModelPlanEstimate{TotalCost: 0},
			CandidateOutcome: &CandidateOutcome{RecommendationThresholdPercent: 500},
		}
		if w.conservativeReductionCrossesThreshold() {
			t.Fatal("zero candidate upper bound with positive baseline lower bound must clear finite threshold")
		}
	})

	t.Run("falls back to WhatIfEvaluation.RecommendationThresholdPercent when CandidateOutcome is nil", func(t *testing.T) {
		// baseLower = 200, candUpper = 101 -> efficiency gain = 98.02% < 100%.
		w := &WhatIfEvaluation{
			Status:                         StatusEvaluatedImproved,
			Baseline:                       intervalPlan(250, 50),
			Candidate:                      ModelPlanEstimate{TotalCost: 101},
			RecommendationThresholdPercent: 100,
		}
		if !w.conservativeReductionCrossesThreshold() {
			t.Fatal("expected fallback to WhatIfEvaluation.RecommendationThresholdPercent to block 98.02% < 100%")
		}
	})
}

func TestPublicationGateFieldsSurviveOptimizeResultJSONRoundTrip(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatal(err)
	}

	looseScanPlan := func(total float64) ModelPlanEstimate {
		return modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{
			TotalCost: total,
			Root: &cost.PlanNode{
				Operator: cost.PlanLooseScan,
				Details:  map[string]any{"lookup_estimate_basis": "suffix_row_marginal"},
			},
		})
	}
	firstMatchPlan := func(total float64) ModelPlanEstimate {
		return modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{
			TotalCost: total,
			Root: &cost.PlanNode{
				Operator: cost.PlanFirstMatch,
				Details:  map[string]any{"lookup_estimate_basis": "unconditioned_ref_fanout"},
			},
		})
	}
	intervalPlan := func(total, lowerDelta float64) ModelPlanEstimate {
		return modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{
			TotalCost: total,
			Root: &cost.PlanNode{
				Operator:  cost.PlanCorrelatedSubquery,
				TotalCost: total,
				Details:   map[string]any{"competing_cost_lower_delta": lowerDelta},
			},
		})
	}

	roundTripFacts := func() *OptimizeResult {
		f := selectedDesignFacts()
		s0 := f.Issues[0].Suggestions[0]
		s1 := f.Issues[1].Suggestions[0]
		f.WhatIf.CandidateOutcome.SelectedDesign = &CandidateScenario{
			Status:                    "EVALUATED",
			DesignFingerprint:         "selected-joint",
			Model:                     f.WhatIf.Model,
			StatisticsIdentity:        "fixture-statistics",
			BaselineDesignFingerprint: "fixture-catalog",
			Plan:                      &f.WhatIf.Candidate,
			Actions: []CandidateScenarioAction{
				{CandidateID: s0.ID, Database: "fixture", Table: "items", Index: &WhatIfCandidateIndex{Name: s0.Index.Name, Columns: []string{"category_id", "price"}}},
				{CandidateID: s1.ID, Database: "fixture", Table: "items", Index: &WhatIfCandidateIndex{Name: s1.Index.Name, Columns: []string{"other_id"}}},
			},
		}
		return f
	}

	t.Run("non-interval plan omits gate fields in JSON", func(t *testing.T) {
		est := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{TotalCost: 250, Root: &cost.PlanNode{Operator: cost.PlanTableScan}})
		raw, err := json.Marshal(est)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, field := range []string{"loose_scan_uses_row_marginal", "first_match_uses_unconditioned_fanout", "cost_lower", "cost_upper", "has_cost_interval"} {
			if strings.Contains(text, field) {
				t.Fatalf("ordinary plan JSON unexpectedly emitted %q: %s", field, text)
			}
		}
	})

	for _, tc := range []struct {
		name     string
		setup    func(f *OptimizeResult)
		wantCode string
	}{
		{
			name: "candidate loose scan row marginal",
			setup: func(f *OptimizeResult) {
				f.WhatIf.Candidate = looseScanPlan(50)
			},
			wantCode: looseScanPublicationCode,
		},
		{
			name: "candidate first match unconditioned fanout",
			setup: func(f *OptimizeResult) {
				f.WhatIf.Candidate = firstMatchPlan(50)
			},
			wantCode: firstMatchPublicationCode,
		},
		{
			name: "baseline loose scan row marginal",
			setup: func(f *OptimizeResult) {
				f.WhatIf.Baseline = looseScanPlan(1000)
			},
			wantCode: baselineLooseScanPublicationCode,
		},
		{
			name: "baseline first match unconditioned fanout",
			setup: func(f *OptimizeResult) {
				f.WhatIf.Baseline = firstMatchPlan(1000)
			},
			wantCode: baselineFirstMatchPublicationCode,
		},
		{
			name: "cost interval crossing threshold",
			setup: func(f *OptimizeResult) {
				// baseLower = 900, candUpper = 880 -> conservative efficiency gain = 2.27% < 5.26%.
				f.WhatIf.Baseline = intervalPlan(1000, 100)
				f.WhatIf.Candidate = ModelPlanEstimate{TotalCost: 880}
				f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.26
			},
			wantCode: costIntervalCrossesThresholdCode,
		},
		{
			name: "zero baseline lower bound cost interval",
			setup: func(f *OptimizeResult) {
				// baseLower = 0 -> cannot prove conservative improvement.
				f.WhatIf.Baseline = intervalPlan(1000, 1000)
				f.WhatIf.Candidate = ModelPlanEstimate{TotalCost: 50}
				f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.26
			},
			wantCode: costIntervalCrossesThresholdCode,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roundTripFacts()
			tc.setup(f)
			f.WhatIf.CandidateOutcome.SelectedDesign.Plan = &f.WhatIf.Candidate

			raw, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			var restored OptimizeResult
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}

			r := BuildPublicReport(&restored, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, catalog)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(r.Recommendations) != 1 {
				t.Fatalf("expected 1 recommendation after JSON round-trip, got %d", len(r.Recommendations))
			}
			rec := r.Recommendations[0]
			if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != tc.wantCode {
				t.Fatalf("after JSON round-trip, decision = (%s, %s), want (ADVISE, %s)", rec.Decision.Outcome, rec.Decision.Code, tc.wantCode)
			}
			if rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
				t.Fatalf("after JSON round-trip, downgraded design leaked quantified benefit: %+v", rec.Benefit)
			}
			for _, a := range rec.Actions {
				if a.Execution.Availability != "ADVISORY_ONLY" || a.Execution.SQL != "" {
					t.Fatalf("after JSON round-trip, downgraded design leaked executable DDL: %+v", a.Execution)
				}
			}
		})
	}

	t.Run("passing interval clears threshold after JSON round-trip and keeps quantified recommendation", func(t *testing.T) {
		f := roundTripFacts()
		// baseLower = 100000, candUpper = 10 -> conservative efficiency gain = 999900% >= 100%.
		f.WhatIf.Baseline = intervalPlan(120000, 20000)
		f.WhatIf.Candidate = ModelPlanEstimate{TotalCost: 10}
		f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 100
		f.WhatIf.CandidateOutcome.SelectedDesign.Plan = &f.WhatIf.Candidate

		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var restored OptimizeResult
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		r := BuildPublicReport(&restored, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, catalog)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Recommendations) != 1 || r.Recommendations[0].Decision.Outcome != "RECOMMEND" || r.Recommendations[0].Benefit.Status != "QUANTIFIED" {
			t.Fatalf("passing interval design should remain RECOMMEND + QUANTIFIED after JSON round-trip, got: %+v", r.Recommendations)
		}
	})

	t.Run("interval threshold notice supports default English, Chinese, and request override", func(t *testing.T) {
		f := selectedDesignFacts()
		f.WhatIf.Baseline = intervalPlan(1000, 100)
		f.WhatIf.Candidate = ModelPlanEstimate{TotalCost: 880}
		f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.26
		for _, tc := range []struct {
			name     string
			factLang string
			reqLang  string
			want     string
		}{
			{"default English", "", "", "conservative efficiency improvement (baseline lower bound / candidate upper bound - 1)"},
			{"Chinese", "zh-CN", "", "保守效率提升（基线成本下界 / 候选成本上界 − 1）"},
			{"request override to Chinese", "", "zh-CN", "保守效率提升（基线成本下界 / 候选成本上界 − 1）"},
			{"request override to English", "", "en", "conservative efficiency improvement (baseline lower bound / candidate upper bound - 1)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				copyFacts := *f
				copyFacts.Language = tc.factLang
				opts := analysis.RequestOptions{}
				if tc.reqLang != "" {
					opts = analysis.ResolveRequestOptions(analysis.WithLanguage(tc.reqLang))
				}
				r := BuildPublicReport(&copyFacts, analysis.AnalysisContext{Mode: "CONNECTED"}, opts, catalog)
				if len(r.Recommendations) != 1 || !strings.Contains(r.Recommendations[0].Decision.Message.Text, tc.want) {
					t.Fatalf("notice text = %+v, want substring %q", r.Recommendations, tc.want)
				}
			})
		}
	})
}
