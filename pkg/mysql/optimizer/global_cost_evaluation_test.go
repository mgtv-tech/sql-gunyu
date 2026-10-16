package optimizer

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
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

	comparison := computeWhatIfEvaluation(ctx, issues)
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
}

func TestComputeWhatIfEvaluationPreservesCandidateBelowImprovementThreshold(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MinImprovementPercent = 500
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

	comparison := computeWhatIfEvaluation(ctx, []*Issue{issue})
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

	comparison := computeWhatIfEvaluation(ctx, []*Issue{issue})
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
	if rejection.SuggestionID != "SUG001" || rejection.Code != WhatIfRejectionLowCardinalityIndexNotUsed ||
		rejection.Reason == "" || rejection.ReasonRef == nil || rejection.Evidence == nil ||
		rejection.Evidence.TableRows != 100000 || len(rejection.Evidence.Columns) != 1 ||
		rejection.Evidence.Columns[0].Column != "status" || rejection.Evidence.Columns[0].Cardinality != 1 ||
		math.Abs(rejection.Evidence.Columns[0].Selectivity-0.00001) > 1e-12 {
		t.Fatalf("candidate rejection = %#v, want explicit unused-index reason", rejection)
	}
	if !strings.Contains(rejection.Reason, "low cardinality") || !strings.Contains(rejection.Reason, "1 distinct value") {
		t.Fatalf("candidate rejection reason = %q, want low-selectivity evidence", rejection.Reason)
	}

	retainWhatIfSelectedIndexSuggestions([]*Issue{issue}, comparison)
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].ID != "SUG001" {
		t.Fatalf("baseline-best evaluated DDL was lost: %#v", issue.Suggestions)
	}
}

func TestComputeWhatIfEvaluationExplainsLowDistinctnessWhenRuleThresholdIsDisabled(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"status": 1})
	issue := &Issue{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", IssueID: "IDX001", Table: "orders",
		IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE status = 1", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MinColumnSelectivity = 0

	comparison := computeWhatIfEvaluation(ctx, []*Issue{issue})
	if comparison == nil || len(comparison.RejectedSuggestions) != 1 {
		t.Fatalf("comparison = %#v, want one candidate rejection", comparison)
	}
	rejection := comparison.RejectedSuggestions[0]
	if rejection.ReasonRef == nil || rejection.ReasonRef.ID != OptWhatIfLowCardinalityCandidateIndexNotUsedReason.ID ||
		!strings.Contains(rejection.Reason, "low cardinality") || strings.Contains(rejection.Reason, "threshold") {
		t.Fatalf("candidate rejection = %#v, want low-distinctness evidence without a disabled threshold", rejection)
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
	comparison := computeWhatIfEvaluation(ctx, []*Issue{issue})
	if comparison == nil || len(comparison.RejectedSuggestions) != 1 {
		t.Fatalf("comparison = %#v, want one localized candidate evaluation", comparison)
	}
	reason := comparison.RejectedSuggestions[0].Reason
	if !strings.Contains(reason, "基数较低") || !strings.Contains(reason, "1 个不同值") {
		t.Fatalf("localized reason = %q, want Chinese low-selectivity explanation", reason)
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
	if rejections[1].Code != WhatIfRejectionCandidateIndexNotUsed ||
		rejections[1].Reason == "" || rejections[1].ReasonRef == nil {
		t.Fatalf("unused-index rejection = %#v", rejections[1])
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

	comparison := computeWhatIfEvaluation(ctx, issues)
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

	comparison := computeWhatIfEvaluation(ctx, issues)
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

	comparison := computeWhatIfEvaluation(ctx, issues)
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
	comparison := computeWhatIfEvaluation(ctx, issues)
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
	withoutTrace := computeWhatIfEvaluation(ctx, issues)
	if withoutTrace == nil || withoutTrace.Trace != nil {
		t.Fatalf("trace should be omitted by default: %#v", withoutTrace)
	}
}
