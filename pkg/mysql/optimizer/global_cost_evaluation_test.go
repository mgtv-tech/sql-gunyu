package optimizer

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestComputeWhatIfEvaluationUsesSameModelAndSelectsUsedIndex(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	issues := []*Issue{{
		ID: "IDX001",
		Suggestions: []*Suggestion{{
			ID:           "SUG001",
			IssueID:      "IDX001",
			Table:        "orders",
			IndexColumns: []string{"user_id"},
			Actions:      []*SugAction{{Type: SugCreateIndex}},
		}},
	}}

	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil {
		t.Fatal("expected a global comparison")
	}
	if comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("status = %s, want %s; warnings=%v unsupported=%v", comparison.Status, StatusEvaluatedImproved, comparison.Warnings, comparison.Unsupported)
	}
	if comparison.Scope != ScopeWholeQuery {
		t.Fatalf("scope = %s, want %s", comparison.Scope, ScopeWholeQuery)
	}
	if comparison.Candidate.TotalCost > comparison.Baseline.TotalCost {
		t.Fatalf("CREATE INDEX invariant violated: before=%f after=%f", comparison.Baseline.TotalCost, comparison.Candidate.TotalCost)
	}
	if comparison.Baseline.OutputRows != comparison.Candidate.OutputRows {
		t.Fatalf("logical output changed: before=%d after=%d", comparison.Baseline.OutputRows, comparison.Candidate.OutputRows)
	}
	if len(comparison.SelectedSuggestions) != 1 || comparison.SelectedSuggestions[0] != "SUG001" {
		t.Fatalf("selected suggestions = %v", comparison.SelectedSuggestions)
	}
	if len(comparison.RejectedSuggestions) != 0 {
		t.Fatalf("rejected suggestions = %#v, want selected suggestion excluded", comparison.RejectedSuggestions)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("used suggested indexes = %v", comparison.UsedSuggestedIndexes)
	}
	if !comparison.PlanChanged {
		t.Fatal("expected access plan to change")
	}
	outcome := comparison.CandidateOutcome
	if outcome == nil || outcome.Decision != CandidateDecisionRecommended ||
		outcome.PrimaryDisposition != CandidateDispositionActionable || len(outcome.Candidates) != 1 {
		t.Fatalf("candidate outcome = %#v, want one recommended candidate", outcome)
	}
	if outcome.RecommendationThresholdPercent != ctx.OptimizationConfig.MinImprovementPercent {
		t.Fatalf("candidate outcome threshold = %f, want %f",
			outcome.RecommendationThresholdPercent, ctx.OptimizationConfig.MinImprovementPercent)
	}
	candidate := outcome.Candidates[0]
	if !candidate.Submitted || !candidate.Evaluated || !candidate.Valid || !candidate.Used ||
		!candidate.Selected || !candidate.Recommended || candidate.Evaluation == nil ||
		candidate.Reason == "" || candidate.ReasonRef == nil {
		t.Fatalf("candidate decision = %#v, want fully evaluated recommendation", candidate)
	}
	if outcome.Counts.CandidatesSubmitted != 1 || outcome.Counts.CandidatesEvaluated != 1 ||
		outcome.Counts.CandidatesSelected != 1 || outcome.Counts.CandidatesRecommended != 1 {
		t.Fatalf("candidate counts = %#v, want submitted/evaluated/selected/recommended=1", outcome.Counts)
	}
	if outcome.Search.Strategy != CandidateSearchExhaustive || outcome.Search.DesignsAttempted != 1 ||
		outcome.Search.DesignsEvaluated != 1 || outcome.Search.Truncated {
		t.Fatalf("candidate search = %#v, want one candidate design plus the precomputed baseline", outcome.Search)
	}
}

func TestComputeWhatIfEvaluationPreservesCandidateBelowImprovementThreshold(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MinImprovementPercent = 800
	issue := &Issue{
		ID: "IDX001",
		Suggestions: []*Suggestion{{
			ID:           "SUG001",
			IssueID:      "IDX001",
			Table:        "orders",
			IndexColumns: []string{"user_id"},
			Actions:      []*SugAction{{Type: SugCreateIndex}},
		}},
	}

	comparison := evaluateIssueSuggestions(ctx, []*Issue{issue})
	if comparison == nil {
		t.Fatal("expected a global comparison")
	}
	if comparison.Status != StatusEvaluatedLowImprovement {
		t.Fatalf("status = %s, want %s; before=%f after=%f speedup=%f", comparison.Status,
			StatusEvaluatedLowImprovement, comparison.Baseline.TotalCost, comparison.Candidate.TotalCost,
			comparison.Change.PredictedSpeedupRatio)
	}
	if comparison.Candidate.TotalCost >= comparison.Baseline.TotalCost {
		t.Fatalf("candidate cost = %f, want below baseline %f", comparison.Candidate.TotalCost, comparison.Baseline.TotalCost)
	}
	if !comparison.PlanChanged {
		t.Fatal("below-threshold candidate plan was replaced by the baseline")
	}
	if len(comparison.SelectedSuggestions) != 0 {
		t.Fatalf("below-threshold candidate remained actionable: selected=%v", comparison.SelectedSuggestions)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("candidate index evidence = %v, want one used index", comparison.UsedSuggestedIndexes)
	}
	if len(comparison.CandidateIndexes) != 1 || comparison.CandidateIndexes[0].SuggestionID != "SUG001" ||
		comparison.CandidateIndexes[0].Table != "orders" ||
		!slices.Equal(comparison.CandidateIndexes[0].Columns, []string{"user_id"}) {
		t.Fatalf("candidate indexes = %#v, want orders(user_id)", comparison.CandidateIndexes)
	}
	if comparison.RecommendationThresholdPercent != ctx.OptimizationConfig.MinImprovementPercent {
		t.Fatalf("recommendation threshold = %f, want %f",
			comparison.RecommendationThresholdPercent, ctx.OptimizationConfig.MinImprovementPercent)
	}
	if len(comparison.RejectedSuggestions) != 1 ||
		comparison.RejectedSuggestions[0].Code != WhatIfRejectionBelowRecommendationThreshold ||
		comparison.RejectedSuggestions[0].Reason == "" || comparison.RejectedSuggestions[0].ReasonRef == nil {
		t.Fatalf("rejected suggestions = %#v, want below-threshold rejection", comparison.RejectedSuggestions)
	}
	if comparison.CandidateOutcome == nil || comparison.CandidateOutcome.Decision != CandidateDecisionNotRecommended ||
		len(comparison.CandidateOutcome.Candidates) != 1 {
		t.Fatalf("candidate outcome = %#v, want evaluated non-recommendation", comparison.CandidateOutcome)
	}
	if comparison.CandidateOutcome.RecommendationThresholdPercent != ctx.OptimizationConfig.MinImprovementPercent {
		t.Fatalf("candidate outcome threshold = %f, want %f",
			comparison.CandidateOutcome.RecommendationThresholdPercent, ctx.OptimizationConfig.MinImprovementPercent)
	}
	candidate := comparison.CandidateOutcome.Candidates[0]
	if !candidate.Selected || candidate.Recommended || candidate.DecisionCode != string(WhatIfRejectionBelowRecommendationThreshold) {
		t.Fatalf("candidate decision = %#v, want selected candidate rejected by threshold", candidate)
	}
	for _, warning := range comparison.Warnings {
		if strings.Contains(warning, "best candidate improvement is below") {
			t.Fatalf("low-improvement conclusion leaked as an unlocalized warning: %q", warning)
		}
	}
	retainWhatIfSelectedIndexSuggestions([]*Issue{issue}, comparison)
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].ID != "SUG001" {
		t.Fatalf("evaluated below-threshold suggestion was lost: %#v", issue.Suggestions)
	}
}

func TestComputeWhatIfEvaluationPreservesBaselineBestCandidateEvidence(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 1})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE status = 1", map[string]*db.TableInfo{"orders": info})
	issue := &Issue{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", IssueID: "IDX001", Table: "orders",
		IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}

	comparison := evaluateIssueSuggestions(ctx, []*Issue{issue})
	if comparison == nil || comparison.Status != StatusEvaluatedBaselineBest {
		t.Fatalf("comparison = %#v, want baseline-best evaluation", comparison)
	}
	if len(comparison.SelectedSuggestions) != 0 || len(comparison.UsedSuggestedIndexes) != 0 {
		t.Fatalf("baseline-best candidate became actionable: selected=%v used=%v",
			comparison.SelectedSuggestions, comparison.UsedSuggestedIndexes)
	}
	if len(comparison.CandidateIndexes) != 1 || comparison.CandidateIndexes[0].SuggestionID != "SUG001" ||
		!slices.Equal(comparison.CandidateIndexes[0].Columns, []string{"status"}) {
		t.Fatalf("candidate evidence = %#v, want evaluated orders(status)", comparison.CandidateIndexes)
	}
	if len(comparison.RejectedSuggestions) != 1 {
		t.Fatalf("rejected suggestions = %#v, want one rejection", comparison.RejectedSuggestions)
	}
	rejection := comparison.RejectedSuggestions[0]
	if rejection.SuggestionID != "SUG001" || rejection.Code != WhatIfRejectionCandidateIndexNotUsed ||
		rejection.Reason == "" || rejection.ReasonRef == nil || rejection.Evidence == nil ||
		rejection.Evidence.TableRows != 100000 || len(rejection.Evidence.Columns) != 1 ||
		rejection.Evidence.Columns[0].Column != "status" || rejection.Evidence.Columns[0].Cardinality != 1 ||
		math.Abs(rejection.Evidence.Columns[0].Selectivity-0.00001) > 1e-12 {
		t.Fatalf("candidate rejection = %#v, want explicit unused-index reason", rejection)
	}
	if rejection.ReasonRef.ID != OptWhatIfCandidateIndexNotUsedSamePlanReason.ID || !strings.Contains(rejection.Reason, "identical to the baseline") {
		t.Fatalf("candidate rejection reason = %q, want recorded plan evidence", rejection.Reason)
	}
	if comparison.CandidateOutcome == nil || comparison.CandidateOutcome.Decision != CandidateDecisionNotRecommended ||
		len(comparison.CandidateOutcome.Candidates) != 1 {
		t.Fatalf("candidate outcome = %#v, want baseline-best decision record", comparison.CandidateOutcome)
	}
	candidate := comparison.CandidateOutcome.Candidates[0]
	if !candidate.Evaluated || candidate.Used || candidate.Selected || candidate.Recommended ||
		candidate.DecisionCode != string(WhatIfRejectionCandidateIndexNotUsed) {
		t.Fatalf("candidate decision = %#v, want evaluated unused candidate", candidate)
	}

	retainWhatIfSelectedIndexSuggestions([]*Issue{issue}, comparison)
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].ID != "SUG001" {
		t.Fatalf("baseline-best evaluated DDL was lost: %#v", issue.Suggestions)
	}
}

func TestComputeWhatIfEvaluationKeepsStatisticsDescriptiveWhenRuleThresholdIsDisabled(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 1})
	issue := &Issue{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", IssueID: "IDX001", Table: "orders",
		IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE status = 1", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MinColumnSelectivity = 0

	comparison := evaluateIssueSuggestions(ctx, []*Issue{issue})
	if comparison == nil || len(comparison.RejectedSuggestions) != 1 {
		t.Fatalf("comparison = %#v, want one candidate rejection", comparison)
	}
	rejection := comparison.RejectedSuggestions[0]
	if rejection.ReasonRef == nil || rejection.ReasonRef.ID != OptWhatIfCandidateIndexNotUsedSamePlanReason.ID ||
		strings.Contains(rejection.Reason, "low cardinality") || strings.Contains(rejection.Reason, "threshold") ||
		rejection.Evidence == nil || rejection.Evidence.Columns[0].Cardinality != 1 {
		t.Fatalf("candidate rejection = %#v, want plan evidence and descriptive NDV without a disabled threshold", rejection)
	}
}

func TestComputeWhatIfEvaluationLocalizesCandidateRejectionReason(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 1})
	issue := &Issue{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", IssueID: "IDX001", Table: "orders",
		IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}

	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE status = 1", map[string]*db.TableInfo{"orders": info})
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	ctx.Catalog = catalog
	ctx.Language = "zh-CN"
	comparison := evaluateIssueSuggestions(ctx, []*Issue{issue})
	if comparison == nil || len(comparison.RejectedSuggestions) != 1 {
		t.Fatalf("comparison = %#v, want one localized candidate evaluation", comparison)
	}
	reason := comparison.RejectedSuggestions[0].Reason
	if !strings.Contains(reason, "未使用") || !strings.Contains(reason, "基线") || strings.Contains(reason, "基数较低") {
		t.Fatalf("localized reason = %q, want Chinese plan-scoped explanation", reason)
	}
}

func TestComputeWhatIfEvaluationLocalizesRecommendedCandidateReason(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load Chinese catalog: %v", err)
	}
	ctx.Catalog = catalog
	ctx.Language = "zh-CN"
	comparison := evaluateIssueSuggestions(ctx, []*Issue{{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", IssueID: "IDX001", Table: "orders",
		IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}})
	if comparison == nil || comparison.CandidateOutcome == nil || len(comparison.CandidateOutcome.Candidates) != 1 {
		t.Fatalf("comparison = %#v, want one recommended candidate outcome", comparison)
	}
	reason := comparison.CandidateOutcome.Candidates[0].Reason
	if !strings.Contains(reason, "整查询模型效率") || !strings.Contains(reason, "推荐阈值") {
		t.Fatalf("recommended reason = %q, want Chinese recommendation explanation", reason)
	}
}

func TestBuildWhatIfRejectedSuggestionsOrdersCandidates(t *testing.T) {
	indexA := db.NewVirtualIndex("orders", "idx_orders_a", []string{"a"}, &db.IndexStats{})
	indexB := db.NewVirtualIndex("orders", "idx_orders_b", []string{"b"}, &db.IndexStats{})
	candidateA := &globalIndexCandidate{SuggestionID: "SUG_A", Database: "test", Table: "orders", Index: indexA}
	candidateB := &globalIndexCandidate{SuggestionID: "SUG_B", Database: "test", Table: "orders", Index: indexB}
	hintOnlyCandidate := &globalIndexCandidate{
		SuggestionID: "SUG_HINT",
		HintChanges:  []SuggestionHintChange{{HintID: "HINT001", Operation: HintChangeRemove}},
	}
	baseline := &cost.QueryPlanEstimate{Valid: true, TotalCost: 100}
	rejections := buildWhatIfRejectedSuggestions(&AnalyzeContext{Language: "en"}, baseline, baseline, []globalCandidateSearchEvaluation{
		{Candidate: candidateB, Valid: false},
		{Candidate: candidateA, Valid: true, Used: true, Plan: &cost.QueryPlanEstimate{Valid: true, TotalCost: 120}},
		{Candidate: hintOnlyCandidate, Valid: false},
	}, nil, nil, 0, false)

	if len(rejections) != 2 || rejections[0].SuggestionID != "SUG_A" || rejections[1].SuggestionID != "SUG_B" {
		t.Fatalf("rejected suggestions = %#v, want stable suggestion-id order", rejections)
	}
	if rejections[0].Code != WhatIfRejectionBaselineCostNotImproved ||
		rejections[0].Reason == "" || rejections[0].ReasonRef == nil {
		t.Fatalf("higher-cost rejection = %#v", rejections[0])
	}
	if rejections[1].Code != WhatIfRejectionEvaluationFailed ||
		rejections[1].Reason == "" || rejections[1].ReasonRef == nil {
		t.Fatalf("invalid-evaluation rejection = %#v", rejections[1])
	}
}

func TestBuildWhatIfRejectedSuggestionsExplainsUnusedCandidateWithSamePlan(t *testing.T) {
	candidate := &globalIndexCandidate{
		SuggestionID: "SUG_UNIQUE",
		Database:     "test",
		Table:        "orders2",
		Index:        db.NewVirtualIndex("orders2", "idx_orders2_unique_value", []string{"unique_value"}, &db.IndexStats{}),
	}
	baseline := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 629938.6, RowsExamined: 5726706, PlanDigest: "d0e6cd67e5f5fbc1",
	}
	design := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 629938.6, RowsExamined: 5726706, PlanDigest: "d0e6cd67e5f5fbc1",
	}

	rejections := buildWhatIfRejectedSuggestions(&AnalyzeContext{Language: "en"}, baseline, design,
		[]globalCandidateSearchEvaluation{{Candidate: candidate, Valid: true, Used: false, Plan: design}},
		nil, nil, 0, false)
	if len(rejections) != 1 {
		t.Fatalf("rejections = %#v, want one unused candidate", rejections)
	}
	rejection := rejections[0]
	if rejection.Code != WhatIfRejectionCandidateIndexNotUsed || rejection.ReasonRef == nil ||
		rejection.ReasonRef.ID != OptWhatIfCandidateIndexNotUsedSamePlanReason.ID {
		t.Fatalf("rejection = %#v, want same-plan explanation", rejection)
	}
	args := rejection.ReasonRef.Args
	if args["PlanDigest"] != "d0e6cd67e5f5fbc1" || args["BaselineCost"] != "629938.6" ||
		args["CandidateCost"] != "629938.6" || args["CostRatio"] != "1" ||
		args["RowsExamined"] != int64(5726706) {
		t.Fatalf("reason args = %#v, want plan and cost evidence", args)
	}
	if !strings.Contains(rejection.Reason, "identical to the baseline") ||
		!strings.Contains(rejection.Reason, "629938.6") {
		t.Fatalf("reason = %q, want rendered same-plan evidence", rejection.Reason)
	}
}

func TestBuildWhatIfRejectedSuggestionsExplainsUnusedCandidateWithDifferentPlan(t *testing.T) {
	candidate := &globalIndexCandidate{
		SuggestionID: "SUG_UNIQUE",
		Database:     "test",
		Table:        "orders2",
		Index:        db.NewVirtualIndex("orders2", "idx_orders2_unique_value", []string{"unique_value"}, &db.IndexStats{}),
	}
	baseline := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 100, RowsExamined: 500, PlanDigest: "baseline-digest",
	}
	design := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 200, RowsExamined: 900, PlanDigest: "design-digest",
	}

	rejections := buildWhatIfRejectedSuggestions(&AnalyzeContext{Language: "en"}, baseline, design,
		[]globalCandidateSearchEvaluation{{Candidate: candidate, Valid: true, Used: false, Plan: design}},
		nil, nil, 0, false)
	if len(rejections) != 1 {
		t.Fatalf("rejections = %#v, want one unused candidate", rejections)
	}
	rejection := rejections[0]
	if rejection.ReasonRef == nil || rejection.ReasonRef.ID != OptWhatIfCandidateIndexNotUsedDifferentPlanReason.ID {
		t.Fatalf("rejection = %#v, want different-plan explanation", rejection)
	}
	args := rejection.ReasonRef.Args
	if args["PlanDigest"] != "design-digest" || args["CostRatio"] != "2" ||
		args["RowsExamined"] != int64(900) {
		t.Fatalf("reason args = %#v, want candidate plan evidence", args)
	}
}

func TestBuildWhatIfRejectedSuggestionsKeepsLowCardinalityDescriptive(t *testing.T) {
	candidate := &globalIndexCandidate{
		SuggestionID: "SUG_STATUS",
		Database:     "test",
		Table:        "orders2",
		Index:        db.NewVirtualIndex("orders2", "idx_orders2_status", []string{"status"}, &db.IndexStats{}),
		Evidence: &IndexEvidence{
			TableRows: 1000,
			Columns:   []IndexColumnEvidence{{Column: "status", Cardinality: 1, Selectivity: 0.001}},
		},
	}
	baseline := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 100, RowsExamined: 500, PlanDigest: "same-digest",
	}
	design := &cost.QueryPlanEstimate{
		Valid: true, TotalCost: 100, RowsExamined: 500, PlanDigest: "same-digest",
	}
	ctx := &AnalyzeContext{Language: "en", OptimizationConfig: &OptimizationConfig{MinColumnSelectivity: 0.1}}

	rejections := buildWhatIfRejectedSuggestions(ctx, baseline, design,
		[]globalCandidateSearchEvaluation{{Candidate: candidate, Valid: true, Used: false, Plan: design}},
		nil, nil, 0, false)
	if len(rejections) != 1 {
		t.Fatalf("rejections = %#v, want one unused candidate", rejections)
	}
	if rejections[0].ReasonRef == nil ||
		rejections[0].ReasonRef.ID != OptWhatIfCandidateIndexNotUsedSamePlanReason.ID ||
		rejections[0].Code != WhatIfRejectionCandidateIndexNotUsed ||
		rejections[0].Evidence.Columns[0].Cardinality != 1 ||
		rejections[0].ReasonRef.Args["PlanDigest"] != "same-digest" {
		t.Fatalf("rejection = %#v, want recorded plan evidence with descriptive statistics", rejections[0])
	}
}

func TestCandidateEvaluationSummaryKeepsCombinationContext(t *testing.T) {
	left := &globalIndexCandidate{SuggestionID: "SUG_A"}
	right := &globalIndexCandidate{SuggestionID: "SUG_B"}
	summary := candidateEvaluationSummary(&WhatIfEvaluation{
		Baseline: ModelPlanEstimate{TotalCost: 100},
	}, globalCandidateSearchEvaluation{
		Candidate: left, Candidates: []*globalIndexCandidate{left, right},
		DesignFingerprint: "design-a-b", Valid: true, Used: true,
		Plan: &cost.QueryPlanEstimate{Valid: true, TotalCost: 40, OutputRows: 5, RowsExamined: 10},
	})
	if summary == nil || summary.DesignFingerprint != "design-a-b" ||
		!slices.Equal(summary.CoCandidateIDs, []string{"SUG_B"}) {
		t.Fatalf("candidate evaluation summary = %#v, want explicit co-candidate context", summary)
	}
	if math.Abs(summary.CostRatio-0.4) > 1e-9 || math.Abs(summary.CostReductionPercent-60) > 1e-9 {
		t.Fatalf("candidate evaluation change = ratio %f reduction %f, want 0.4 and 60%%",
			summary.CostRatio, summary.CostReductionPercent)
	}
}

func TestCandidateOutcomeReportsGreedySearchCoverage(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 1000})
	ctx := buildGlobalCostContext(t,
		"SELECT id FROM orders WHERE user_id = 42 AND tenant_id = 7",
		map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MaxGlobalCandidates = 1
	issues := []*Issue{
		{ID: "IDX_USER", Suggestions: []*Suggestion{{
			ID: "SUG_USER", IssueID: "IDX_USER", Table: "orders",
			IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
		{ID: "IDX_TENANT", Suggestions: []*Suggestion{{
			ID: "SUG_TENANT", IssueID: "IDX_TENANT", Table: "orders",
			IndexColumns: []string{"tenant_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
	}

	evaluation := evaluateIssueSuggestions(ctx, issues)
	if evaluation == nil || evaluation.CandidateOutcome == nil {
		t.Fatalf("evaluation = %#v, want candidate outcome", evaluation)
	}
	search := evaluation.CandidateOutcome.Search
	if search.Strategy != CandidateSearchGreedy || search.CandidateLimit != 1 ||
		search.DesignsAttempted == 0 || search.DesignsEvaluated == 0 {
		t.Fatalf("candidate search = %#v, want recorded greedy coverage", search)
	}
	if evaluation.CandidateOutcome.Counts.CandidatesSubmitted != 2 || len(evaluation.CandidateOutcome.Candidates) != 2 {
		t.Fatalf("candidate outcome = %#v, want two submitted candidates", evaluation.CandidateOutcome)
	}
}

func TestRetainWhatIfSelectedIndexSuggestions(t *testing.T) {
	selectedIndex := &Suggestion{
		ID: "SUG_SELECTED", Actions: []*SugAction{{Type: SugCreateIndex}},
	}
	rejectedIndex := &Suggestion{
		ID: "SUG_REJECTED", Actions: []*SugAction{{Type: SugCoveringIndex}},
	}
	nonIndex := &Suggestion{
		ID: "SUG_REWRITE", Actions: []*SugAction{{Type: SugRewriteSQL}},
	}
	issues := []*Issue{{Suggestions: []*Suggestion{selectedIndex, rejectedIndex, nonIndex}}}

	retainWhatIfSelectedIndexSuggestions(issues, &WhatIfEvaluation{
		SelectedSuggestions: []string{selectedIndex.ID},
	})

	if len(issues[0].Suggestions) != 2 || issues[0].Suggestions[0] != selectedIndex || issues[0].Suggestions[1] != nonIndex {
		t.Fatalf("retained suggestions = %#v, want selected index and non-index suggestion", issues[0].Suggestions)
	}
}

func TestRetainWhatIfSelectedIndexSuggestionsRemovesUnevaluableIndexDDL(t *testing.T) {
	issue := &Issue{Suggestions: []*Suggestion{{
		ID: "SUG_INDEX", Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}

	retainWhatIfSelectedIndexSuggestions([]*Issue{issue}, &WhatIfEvaluation{
		Status: StatusNotEvaluableStats,
	})

	if len(issue.Suggestions) != 0 {
		t.Fatalf("suggestions = %#v, want no unevaluated index DDL", issue.Suggestions)
	}
}

func TestRetainWhatIfSelectedIndexSuggestionsWithoutEvaluationIsNoOp(t *testing.T) {
	suggestion := &Suggestion{ID: "SUG_INDEX", Actions: []*SugAction{{Type: SugCreateIndex}}}
	issue := &Issue{Suggestions: []*Suggestion{suggestion}}

	retainWhatIfSelectedIndexSuggestions([]*Issue{issue}, nil)

	if len(issue.Suggestions) != 1 || issue.Suggestions[0] != suggestion {
		t.Fatalf("suggestions = %#v, want unchanged suggestions", issue.Suggestions)
	}
}

func TestComputeWhatIfEvaluationRemovesForceIndexConstraint(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 2})
	addGlobalCostExistingIndex(info, "idx_status", []string{"status"}, 2)
	addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t,
		"SELECT id FROM orders FORCE INDEX (idx_status) WHERE status = 1 AND user_id = 42",
		map[string]*db.TableInfo{"orders": info})
	constraints := cost.BuildPlanConstraints(ctx.VTable)
	if len(constraints.IndexHints) != 1 {
		t.Fatalf("constraints=%+v", constraints.IndexHints)
	}
	hint := constraints.IndexHints[0]
	issues := []*Issue{{
		ID: "HINT001",
		Suggestions: []*Suggestion{{
			ID: "SUG_REMOVE_FORCE", IssueID: "HINT001", Table: "orders",
			Actions: []*SugAction{{Type: SugRemoveForce}},
			HintChanges: []SuggestionHintChange{{
				HintID: hint.ID, Operation: HintChangeRemove, Table: "orders",
				HintType: "FORCE", HintScope: "ALL", IndexNames: []string{"idx_status"},
			}},
		}},
	}}

	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison=%+v", comparison)
	}
	if comparison.Baseline.IndexUsed != "idx_status" || comparison.Candidate.IndexUsed != "idx_user" {
		t.Fatalf("before=%+v after=%+v", comparison.Baseline, comparison.Candidate)
	}
	if len(comparison.SelectedSuggestions) != 1 || comparison.SelectedSuggestions[0] != "SUG_REMOVE_FORCE" {
		t.Fatalf("selected=%v", comparison.SelectedSuggestions)
	}
	if len(comparison.ConstraintChanges) != 1 || comparison.ConstraintChanges[0].HintID != hint.ID {
		t.Fatalf("constraint changes=%+v", comparison.ConstraintChanges)
	}
	if comparison.BaselineConstraints == comparison.CandidateConstraints {
		t.Fatal("constraint fingerprints must change after removing FORCE INDEX")
	}
}

func TestComputeWhatIfEvaluationRemovesIgnoreIndexConstraint(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 2})
	addGlobalCostExistingIndex(info, "idx_status", []string{"status"}, 2)
	addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t,
		"SELECT id FROM orders IGNORE INDEX (idx_user) WHERE status = 1 AND user_id = 42",
		map[string]*db.TableInfo{"orders": info})
	constraints := cost.BuildPlanConstraints(ctx.VTable)
	if len(constraints.IndexHints) != 1 {
		t.Fatalf("constraints=%+v", constraints.IndexHints)
	}
	hint := constraints.IndexHints[0]
	issues := []*Issue{{
		ID: "HINT_IGNORE",
		Suggestions: []*Suggestion{{
			ID: "SUG_REMOVE_IGNORE", IssueID: "HINT_IGNORE", Table: "orders",
			Actions: []*SugAction{{Type: SugRemoveIgnore}},
			HintChanges: []SuggestionHintChange{{
				HintID: hint.ID, Operation: HintChangeRemove, Table: "orders",
				HintType: "IGNORE", HintScope: "ALL", IndexNames: []string{"idx_user"},
			}},
		}},
	}}

	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison=%+v", comparison)
	}
	if comparison.Candidate.IndexUsed != "idx_user" {
		t.Fatalf("after=%+v", comparison.Candidate)
	}
	if len(comparison.ConstraintChanges) != 1 || comparison.ConstraintChanges[0].HintType != "IGNORE" {
		t.Fatalf("constraint changes=%+v", comparison.ConstraintChanges)
	}
}

func TestComputeWhatIfEvaluationKeepsBeneficialForceIndexConstraint(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t,
		"SELECT id FROM orders FORCE INDEX (idx_user) WHERE user_id = 42",
		map[string]*db.TableInfo{"orders": info})
	constraints := cost.BuildPlanConstraints(ctx.VTable)
	if len(constraints.IndexHints) != 1 {
		t.Fatalf("constraints=%+v", constraints.IndexHints)
	}
	hint := constraints.IndexHints[0]
	issues := []*Issue{{
		ID: "HINT_FORCE_GOOD",
		Suggestions: []*Suggestion{{
			ID: "SUG_REMOVE_GOOD_FORCE", IssueID: "HINT_FORCE_GOOD", Table: "orders",
			Actions: []*SugAction{{Type: SugRemoveForce}},
			HintChanges: []SuggestionHintChange{{
				HintID: hint.ID, Operation: HintChangeRemove, Table: "orders",
				HintType: "FORCE", HintScope: "ALL", IndexNames: []string{"idx_user"},
			}},
		}},
	}}

	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedBaselineBest {
		t.Fatalf("comparison=%+v", comparison)
	}
	if len(comparison.SelectedSuggestions) != 0 || len(comparison.ConstraintChanges) != 0 {
		t.Fatalf("selected=%v constraint changes=%+v", comparison.SelectedSuggestions, comparison.ConstraintChanges)
	}
	if comparison.BaselineConstraints != comparison.CandidateConstraints {
		t.Fatalf("before constraints=%s after constraints=%s", comparison.BaselineConstraints, comparison.CandidateConstraints)
	}
}

func TestHintRemovalSuggestionCarriesStructuredMutation(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 2})
	ctx := buildGlobalCostContext(t,
		"SELECT id FROM orders FORCE INDEX FOR JOIN (idx_status) WHERE status = 1",
		map[string]*db.TableInfo{"orders": info})
	hints := collectIndexHintsFromVTable(ctx.VTable, "orders")
	if len(hints) != 1 || hints[0].HintID == "" || hints[0].HintScope != parser.IndexHintForJoin {
		t.Fatalf("hints=%+v", hints)
	}
	issues := makeForceIndexDecision(&AdvisorContext{AnalyzeContext: ctx}, ctx.VTable, hints[0],
		&cost.QueryCost{TotalCost: 100}, &cost.QueryCost{TotalCost: 10}, nil, nil,
		"orders", "idx_status", 5, info)
	if len(issues) != 1 || len(issues[0].Suggestions) != 1 {
		t.Fatalf("issues=%+v", issues)
	}
	suggestion := issues[0].Suggestions[0]
	if len(suggestion.HintChanges) != 1 || suggestion.HintChanges[0].HintID != hints[0].HintID {
		t.Fatalf("hint changes=%+v", suggestion.HintChanges)
	}
	if len(suggestion.Actions) != 1 || suggestion.Actions[0].Type != SugRemoveForce {
		t.Fatalf("actions=%+v", suggestion.Actions)
	}
}

func TestInternalWhatIfVersionedPlanCacheInvalidatesOnDesignStatsAndOptions(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	first, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || first == nil || !first.Valid {
		t.Fatalf("first=%#v err=%v", first, err)
	}
	stats := backend.CacheStats()
	if stats.Misses != 1 || stats.Hits != 0 || stats.Entries != 1 {
		t.Fatalf("first cache stats=%+v", stats)
	}
	second, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || second == nil || second.PlanDigest != first.PlanDigest {
		t.Fatalf("second=%#v err=%v", second, err)
	}
	stats = backend.CacheStats()
	if stats.Hits != 1 || stats.Misses != 1 {
		t.Fatalf("second cache stats=%+v", stats)
	}
	second.Root.TotalCost = 0
	third, _ := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if third.Root.TotalCost <= 0 {
		t.Fatal("cached plans must be returned as independent clones")
	}

	index, err := info.BuildVirtualIndex("orders", []string{"user_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	if _, err = backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	afterDesign := backend.CacheStats()
	if afterDesign.Misses <= stats.Misses {
		t.Fatalf("design change did not miss cache: before=%+v after=%+v", stats, afterDesign)
	}

	info.Stats.TotalRows = 200000
	info.Meta.Rows = 200000
	if _, err = backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	afterStats := backend.CacheStats()
	if afterStats.Misses <= afterDesign.Misses {
		t.Fatalf("stats change did not invalidate cache: before=%+v after=%+v", afterDesign, afterStats)
	}

	options := cost.DefaultGlobalOptimizeOptions()
	options.DisableMRR = true
	if _, err = backend.Optimize(context.Background(), logical, baseline, options); err != nil {
		t.Fatal(err)
	}
	afterOptions := backend.CacheStats()
	if afterOptions.Misses <= afterStats.Misses {
		t.Fatalf("options change did not invalidate cache: before=%+v after=%+v", afterStats, afterOptions)
	}
}

func TestInternalWhatIfReusesVersionedAccessPathAndCardinalityCaches(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT u.id FROM users u JOIN orders o ON u.id = o.user_id", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	if _, err = backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	before := backend.CacheStats()
	if before.AccessPathMisses < 2 || before.CardinalityMisses == 0 {
		t.Fatalf("initial cache stats=%+v", before)
	}

	index, err := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	if _, err = backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	after := backend.CacheStats()
	if after.AccessPathHits <= before.AccessPathHits {
		t.Fatalf("unchanged users access path was not reused: before=%+v after=%+v", before, after)
	}
	if after.AccessPathMisses <= before.AccessPathMisses {
		t.Fatalf("changed orders design should miss access cache: before=%+v after=%+v", before, after)
	}
	if after.CardinalityHits <= before.CardinalityHits {
		t.Fatalf("design-independent JOIN cardinality was not reused: before=%+v after=%+v", before, after)
	}
}

func TestComputeWhatIfEvaluationEmitsOptionalOptimizationTrace(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 10})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.EnableOptimizationTrace = true
	ctx.OptimizationConfig.MaxOptimizationTraceEntries = 16
	issues := []*Issue{
		{ID: "IDX_USER", Suggestions: []*Suggestion{{
			ID: "SUG_USER", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
		{ID: "IDX_STATUS", Suggestions: []*Suggestion{{
			ID: "SUG_STATUS", Table: "orders", IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
	}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Trace == nil {
		t.Fatalf("comparison=%#v, want optimization trace", comparison)
	}
	trace := comparison.Trace
	if len(trace.CandidateDesigns) < 3 || len(trace.RejectedPlans) == 0 {
		t.Fatalf("candidate traces=%v rejected=%v", trace.CandidateDesigns, trace.RejectedPlans)
	}
	if trace.BaselinePlan.PlanDigest == "" || trace.SelectedPlan.PlanDigest == "" || trace.SelectedPlan.PlanDigest != comparison.Candidate.PlanDigest {
		t.Fatalf("baseline=%+v selected=%+v", trace.BaselinePlan, trace.SelectedPlan)
	}
	if len(trace.StatsSources) != 1 || trace.StatsSources[0].Table != "orders" || trace.StatsSources[0].Version == "" {
		t.Fatalf("stats trace=%v", trace.StatsSources)
	}
	if !trace.Validation.Attempted || trace.Cache.Misses == 0 || trace.Cache.Entries == 0 || trace.Cache.Version == "" {
		t.Fatalf("validation=%+v cache=%+v", trace.Validation, trace.Cache)
	}
	selected := 0
	for _, design := range trace.CandidateDesigns {
		if design.Selected {
			selected++
		}
	}
	if selected != 1 {
		t.Fatalf("selected design count=%d traces=%v", selected, trace.CandidateDesigns)
	}

	ctx.OptimizationConfig.EnableOptimizationTrace = false
	withoutTrace := evaluateIssueSuggestions(ctx, issues)
	if withoutTrace == nil || withoutTrace.Trace != nil {
		t.Fatalf("trace should be omitted by default: %#v", withoutTrace)
	}
}

func TestComputeWhatIfEvaluationLocalizesCandidateReasonsInChineseAndEnglish(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000})

	// 1. SUGGESTION_INCOMPLETE (Table == "")
	incompleteIssue := &Issue{
		ID:       "IDX001",
		Category: IssueCategoryIndex,
		Suggestions: []*Suggestion{{
			ID:      "SUG_NO_TABLE",
			Table:   "",
			Actions: []*SugAction{{Type: SugCreateIndex}},
		}},
	}

	// 2. UNSUPPORTED_SUGGESTION_ACTION
	unsupportedIssue := &Issue{
		ID:       "IDX002",
		Category: IssueCategoryIndex,
		Suggestions: []*Suggestion{{
			ID:      "SUG_UNSUPPORTED",
			Table:   "orders",
			Actions: []*SugAction{{Type: SuggestionType("UNSUPPORTED_ACTION")}},
		}},
	}

	// 3. DEDUPLICATED_EQUIVALENT_CANDIDATE
	dedupIssue := &Issue{
		ID:       "IDX003",
		Category: IssueCategoryIndex,
		Suggestions: []*Suggestion{
			{
				ID:           "SUG_A",
				Table:        "orders",
				IndexColumns: []string{"user_id"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
			},
			{
				ID:           "SUG_B",
				Table:        "orders",
				IndexColumns: []string{"user_id"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
			},
		},
	}

	// 4. HINT_MUTATION_UNAVAILABLE
	hintIssue := &Issue{
		ID:       "HINT001",
		Category: IssueCategoryIndex,
		Suggestions: []*Suggestion{{
			ID:      "SUG_HINT_UNAVAIL",
			Table:   "orders",
			Actions: []*SugAction{{Type: SugRemoveForce}},
			HintChanges: []SuggestionHintChange{{
				HintID: "UNKNOWN_HINT", Operation: HintChangeRemove, Table: "orders",
			}},
		}},
	}

	t.Run("English default", func(t *testing.T) {
		ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
		ctx.Language = "en"
		eval := evaluateIssueSuggestions(ctx, []*Issue{incompleteIssue, unsupportedIssue, dedupIssue, hintIssue})
		if eval == nil || eval.CandidateOutcome == nil {
			t.Fatal("expected candidate outcome")
		}
		reasonMap := make(map[string]CandidateReason)
		for _, r := range eval.CandidateOutcome.Reasons {
			reasonMap[r.Code] = r
		}
		if r, ok := reasonMap["SUGGESTION_INCOMPLETE"]; !ok || r.Message != "Candidate suggestion has no target table or executable action" {
			t.Fatalf("SUGGESTION_INCOMPLETE message = %q", r.Message)
		}
		if r, ok := reasonMap["UNSUPPORTED_SUGGESTION_ACTION"]; !ok || r.Message != "Candidate suggestion contains no supported index or hint mutation" {
			t.Fatalf("UNSUPPORTED_SUGGESTION_ACTION message = %q", r.Message)
		}
		if r, ok := reasonMap["DEDUPLICATED_EQUIVALENT_CANDIDATE"]; !ok || r.Message != "An equivalent candidate was already submitted to whole-query search" {
			t.Fatalf("DEDUPLICATED_EQUIVALENT_CANDIDATE message = %q", r.Message)
		}
		if r, ok := reasonMap["HINT_MUTATION_UNAVAILABLE"]; !ok || r.Message != "The structured index-hint mutation is unavailable" {
			t.Fatalf("HINT_MUTATION_UNAVAILABLE message = %q", r.Message)
		}
	})

	t.Run("Chinese localization", func(t *testing.T) {
		ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
		ctx.Language = "zh"
		ctx.Catalog = sqli18n.NewCatalog()
		if err := ctx.Catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
			t.Fatalf("load common zh catalog: %v", err)
		}
		eval := evaluateIssueSuggestions(ctx, []*Issue{incompleteIssue, unsupportedIssue, dedupIssue, hintIssue})
		if eval == nil || eval.CandidateOutcome == nil {
			t.Fatal("expected candidate outcome")
		}
		reasonMap := make(map[string]CandidateReason)
		for _, r := range eval.CandidateOutcome.Reasons {
			reasonMap[r.Code] = r
		}
		if r, ok := reasonMap["SUGGESTION_INCOMPLETE"]; !ok || r.Message != "候选建议缺少目标表或可执行动作" {
			t.Fatalf("SUGGESTION_INCOMPLETE message = %q, want Chinese translation", r.Message)
		}
		if r, ok := reasonMap["UNSUPPORTED_SUGGESTION_ACTION"]; !ok || r.Message != "候选建议不包含受支持的索引或索引提示变更" {
			t.Fatalf("UNSUPPORTED_SUGGESTION_ACTION message = %q, want Chinese translation", r.Message)
		}
		if r, ok := reasonMap["DEDUPLICATED_EQUIVALENT_CANDIDATE"]; !ok || r.Message != "全查询搜索中已提交等价的候选方案" {
			t.Fatalf("DEDUPLICATED_EQUIVALENT_CANDIDATE message = %q, want Chinese translation", r.Message)
		}
		if r, ok := reasonMap["HINT_MUTATION_UNAVAILABLE"]; !ok || r.Message != "无法获得结构化的索引提示变更信息" {
			t.Fatalf("HINT_MUTATION_UNAVAILABLE message = %q, want Chinese translation", r.Message)
		}
	})
}

func TestCandidateReasonFromIssuePreservesMessageRef(t *testing.T) {
	issue := &Issue{
		ID:         "SCAN001",
		Rule:       "table_index",
		Category:   IssueCategoryIndex,
		Type:       IssueFullTableScan,
		Table:      "orders",
		Message:    "Full table scan occurred",
		MessageRef: NewMessageRef(OptSmallTableWarning, map[string]any{"Table": "orders", "Rows": 100}),
	}
	ctx := &AnalyzeContext{
		Language: "zh",
		Catalog:  sqli18n.NewCatalog(),
	}
	if err := ctx.Catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}
	reason := candidateReasonFromIssue(ctx, issue)
	if reason.MessageRef == nil || reason.MessageRef.ID != OptSmallTableWarning.ID {
		t.Fatalf("MessageRef = %+v, want %s", reason.MessageRef, OptSmallTableWarning.ID)
	}
	if reason.Code != "TABLE_BELOW_SIZE_THRESHOLD" {
		t.Fatalf("Code = %s, want TABLE_BELOW_SIZE_THRESHOLD", reason.Code)
	}
}
