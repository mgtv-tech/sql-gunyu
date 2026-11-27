package optimizer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

const globalCostWhatIfGoldenSnapshotDir = "testdata/global_cost_what_if_golden"

type globalCostWhatIfGoldenCase struct {
	Name                    string
	Build                   func(*testing.T) (*AnalyzeContext, []*Issue)
	Status                  WhatIfStatus
	SelectedSuggestions     []string
	UsedSuggestedIndexes    []string
	RequireUnsupported      bool
	RequireCandidateBetter  bool
	RequireConstraintChange bool
	RejectionCodes          []WhatIfSuggestionRejectionCode
}

func TestGlobalCostWhatIfGolden(t *testing.T) {
	cases := []globalCostWhatIfGoldenCase{
		{
			Name: "evaluated_improved",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000})
				ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
				return ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_USER", "SUG_USER", "orders", "user_id")}
			},
			Status:                 StatusEvaluatedImproved,
			SelectedSuggestions:    []string{"SUG_USER"},
			UsedSuggestedIndexes:   []string{"test.orders.idx_orders_user_id"},
			RequireCandidateBetter: true,
			RejectionCodes:         nil,
		},
		{
			Name: "evaluated_hint_removal",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "status": 2, "user_id": 10000})
				addGlobalCostExistingIndex(info, "idx_status", []string{"status"}, 2)
				addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 10000)
				ctx := buildGlobalCostContext(t,
					"SELECT id FROM orders FORCE INDEX (idx_status) WHERE status = 1 AND user_id = 42",
					map[string]*db.TableInfo{"orders": info})
				constraints := cost.BuildPlanConstraints(ctx.VTable)
				if len(constraints.IndexHints) != 1 {
					t.Fatalf("index hints=%+v, want one FORCE INDEX constraint", constraints.IndexHints)
				}
				hint := constraints.IndexHints[0]
				issue := &Issue{ID: "HINT_FORCE", Suggestions: []*Suggestion{{
					ID: "SUG_REMOVE_FORCE", IssueID: "HINT_FORCE", Table: "orders",
					Actions: []*SugAction{{Type: SugRemoveForce}},
					HintChanges: []SuggestionHintChange{{
						HintID: hint.ID, Operation: HintChangeRemove, Table: "orders",
						HintType: "FORCE", HintScope: "ALL", IndexNames: []string{"idx_status"},
					}},
				}}}
				return ctx, []*Issue{issue}
			},
			Status:                  StatusEvaluatedImproved,
			SelectedSuggestions:     []string{"SUG_REMOVE_FORCE"},
			RequireCandidateBetter:  true,
			RequireConstraintChange: true,
			RejectionCodes:          nil,
		},
		{
			Name: "evaluated_baseline_best",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "status": 1})
				ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE status = 1", map[string]*db.TableInfo{"orders": info})
				return ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_STATUS", "SUG_STATUS", "orders", "status")}
			},
			Status:         StatusEvaluatedBaselineBest,
			RejectionCodes: []WhatIfSuggestionRejectionCode{WhatIfRejectionCandidateIndexNotUsed},
		},
		{
			Name: "evaluated_low_improvement",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10})
				ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
				ctx.OptimizationConfig.MinImprovementPercent = 800
				return ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_USER", "SUG_USER", "orders", "user_id")}
			},
			Status:                 StatusEvaluatedLowImprovement,
			UsedSuggestedIndexes:   []string{"test.orders.idx_orders_user_id"},
			RequireCandidateBetter: true,
			RejectionCodes:         []WhatIfSuggestionRejectionCode{WhatIfRejectionBelowRecommendationThreshold},
		},
		{
			Name: "not_evaluable_no_candidate",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000})
				return buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info}), nil
			},
			Status: StatusNotEvaluableNoCandidate,
		},
		{
			Name: "not_evaluable_unsupported_sql",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				infos := map[string]*db.TableInfo{
					"users":  globalCostTableInfo("users", 1000, map[string]int64{"id": 1000}),
					"orders": globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000}),
				}
				ctx := buildGlobalCostContext(t, "SELECT u.id FROM users u JOIN orders o ON 1 = 1", infos)
				return ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_USER", "SUG_USER", "orders", "user_id")}
			},
			Status:             StatusNotEvaluableUnsupported,
			RequireUnsupported: true,
		},
		{
			Name: "not_evaluable_stats",
			Build: func(t *testing.T) (*AnalyzeContext, []*Issue) {
				info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "tenant_id": 1000})
				addGlobalCostRangePartitions(info)
				ctx := buildGlobalCostContext(t, "SELECT id FROM orders PARTITION(missing) WHERE tenant_id = 42", map[string]*db.TableInfo{"orders": info})
				return ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_TENANT", "SUG_TENANT", "orders", "tenant_id")}
			},
			Status:             StatusNotEvaluableStats,
			RequireUnsupported: true,
		},
	}

	expectedFiles := make(map[string]struct{}, len(cases))
	for _, test := range cases {
		test := test
		expectedFiles[test.Name+".golden.json"] = struct{}{}
		t.Run(test.Name, func(t *testing.T) {
			ctx, issues := test.Build(t)
			evaluation := evaluateIssueSuggestions(ctx, issues)
			assertGlobalCostWhatIfGoldenSemantics(t, test, evaluation)

			result := &OptimizeResult{
				SQL:            ctx.SQL,
				Status:         AnalysisStatusComplete,
				Issues:         []*Issue{},
				WhatIf:         evaluation,
				TablesAnalyzed: sortedGlobalCostGoldenTableNames(ctx.EnsureTableInfos()),
			}
			got := marshalGlobalCostGoldenPublicResult(t, result)

			secondCtx, secondIssues := test.Build(t)
			secondEvaluation := evaluateIssueSuggestions(secondCtx, secondIssues)
			assertGlobalCostWhatIfGoldenSemantics(t, test, secondEvaluation)
			secondGot := marshalGlobalCostGoldenPublicResult(t, &OptimizeResult{
				SQL:            secondCtx.SQL,
				Status:         AnalysisStatusComplete,
				Issues:         []*Issue{},
				WhatIf:         secondEvaluation,
				TablesAnalyzed: sortedGlobalCostGoldenTableNames(secondCtx.TableInfos),
			})
			if !bytes.Equal(got, secondGot) {
				t.Fatalf("public what_if JSON is nondeterministic:\n%s", firstGlobalCostGoldenDifference(got, secondGot))
			}

			path := filepath.Join(globalCostWhatIfGoldenSnapshotDir, test.Name+".golden.json")
			if *updateGlobalCostGolden {
				if err := os.MkdirAll(globalCostWhatIfGoldenSnapshotDir, 0o755); err != nil {
					t.Fatalf("create what-if golden directory: %v", err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatalf("write what-if golden %s: %v", path, err)
				}
				return
			}

			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read what-if golden %s: %v; initialize it with %s", path, err, globalCostWhatIfGoldenUpdateCommand(test.Name))
			}
			if !bytes.Equal(want, got) {
				t.Fatalf("public what_if JSON changed:\n%s\nReview the contract change, then run: %s",
					firstGlobalCostGoldenDifference(want, got), globalCostWhatIfGoldenUpdateCommand(test.Name))
			}
		})
	}
	assertNoStaleGlobalCostGoldenSnapshotsInDir(t, globalCostWhatIfGoldenSnapshotDir, expectedFiles)
}

func globalCostGoldenCreateIndexIssue(issueID, suggestionID, table string, columns ...string) *Issue {
	return &Issue{ID: issueID, Suggestions: []*Suggestion{{
		ID: suggestionID, IssueID: issueID, Table: table,
		IndexColumns: append([]string(nil), columns...),
		Actions:      []*SugAction{{Type: SugCreateIndex}},
	}}}
}

func assertGlobalCostWhatIfGoldenSemantics(t *testing.T, test globalCostWhatIfGoldenCase, evaluation *WhatIfEvaluation) {
	t.Helper()
	if evaluation == nil {
		t.Fatal("what-if evaluation is nil")
	}
	if evaluation.Status != test.Status || evaluation.Scope != ScopeWholeQuery {
		t.Fatalf("status/scope=%s/%s, want %s/%s", evaluation.Status, evaluation.Scope, test.Status, ScopeWholeQuery)
	}
	if evaluation.Model.Name != internalCostModelName || evaluation.Model.Unit != internalCostUnit {
		t.Fatalf("model=%+v, want internal model identity", evaluation.Model)
	}
	assertCandidateOutcomeConsistency(t, evaluation)
	if !slices.Equal(evaluation.SelectedSuggestions, test.SelectedSuggestions) {
		t.Fatalf("selected suggestions=%v, want %v", evaluation.SelectedSuggestions, test.SelectedSuggestions)
	}
	if !slices.Equal(evaluation.UsedSuggestedIndexes, test.UsedSuggestedIndexes) {
		t.Fatalf("used suggested indexes=%v, want %v", evaluation.UsedSuggestedIndexes, test.UsedSuggestedIndexes)
	}
	for _, idx := range evaluation.CandidateIndexes {
		if idx.Database != "test" {
			t.Fatalf("CandidateIndexes.Database=%q table=%q name=%q, want database test", idx.Database, idx.Table, idx.Name)
		}
	}
	selected := make(map[string]bool, len(evaluation.SelectedSuggestions))
	for _, suggestionID := range evaluation.SelectedSuggestions {
		selected[suggestionID] = true
	}
	rejectionCodes := make([]WhatIfSuggestionRejectionCode, 0, len(evaluation.RejectedSuggestions))
	for _, rejection := range evaluation.RejectedSuggestions {
		if rejection.SuggestionID == "" || rejection.Reason == "" || rejection.ReasonRef == nil {
			t.Fatalf("rejected suggestion lacks stable identity or explanation: %+v", rejection)
		}
		if selected[rejection.SuggestionID] {
			t.Fatalf("selected suggestion %q also appears in rejected suggestions", rejection.SuggestionID)
		}
		rejectionCodes = append(rejectionCodes, rejection.Code)
	}
	if !slices.Equal(rejectionCodes, test.RejectionCodes) {
		t.Fatalf("rejection codes=%v, want %v", rejectionCodes, test.RejectionCodes)
	}
	if test.RequireUnsupported && len(evaluation.Unsupported) == 0 {
		t.Fatal("expected an explicit unsupported reason")
	}
	if test.RequireConstraintChange {
		if len(evaluation.ConstraintChanges) == 0 {
			t.Fatal("expected a structured constraint change")
		}
		if evaluation.BaselineConstraints == evaluation.CandidateConstraints {
			t.Fatal("constraint fingerprints did not change")
		}
	}

	switch test.Status {
	case StatusEvaluatedImproved, StatusEvaluatedNoChange, StatusEvaluatedLowImprovement, StatusEvaluatedBaselineBest:
		if evaluation.Baseline.OutputRows != evaluation.Candidate.OutputRows {
			t.Fatalf("output rows changed: before=%d after=%d", evaluation.Baseline.OutputRows, evaluation.Candidate.OutputRows)
		}
		if evaluation.Candidate.TotalCost > evaluation.Baseline.TotalCost+globalCostGoldenTolerance(evaluation.Baseline.TotalCost) {
			t.Fatalf("candidate cost=%f exceeds baseline=%f", evaluation.Candidate.TotalCost, evaluation.Baseline.TotalCost)
		}
		if test.RequireCandidateBetter && evaluation.Candidate.TotalCost >= evaluation.Baseline.TotalCost-globalCostGoldenTolerance(evaluation.Baseline.TotalCost) {
			t.Fatalf("candidate cost=%f, want less than baseline=%f", evaluation.Candidate.TotalCost, evaluation.Baseline.TotalCost)
		}
	default:
		if !reflect.DeepEqual(evaluation.Baseline, ModelPlanEstimate{}) || !reflect.DeepEqual(evaluation.Candidate, ModelPlanEstimate{}) || evaluation.Change != (PredictedChange{}) {
			t.Fatalf("not-evaluable result exposes model estimates: %+v", evaluation)
		}
		if evaluation.Alignment.Attempted {
			t.Fatal("not-evaluable result must not claim baseline alignment was attempted")
		}
	}
}

func assertCandidateOutcomeConsistency(t *testing.T, evaluation *WhatIfEvaluation) {
	t.Helper()
	outcome := evaluation.CandidateOutcome
	if outcome == nil {
		t.Fatal("candidate outcome is nil")
	}
	if outcome.Search.Strategy == "" {
		t.Fatal("candidate search strategy is empty")
	}
	submitted, evaluated, used, selected, recommended := 0, 0, 0, 0, 0
	seen := make(map[string]bool, len(outcome.Candidates))
	recommendedIDs := make([]string, 0)
	for _, candidate := range outcome.Candidates {
		if candidate.CandidateID == "" || seen[candidate.CandidateID] {
			t.Fatalf("candidate has empty or duplicate identity: %+v", candidate)
		}
		seen[candidate.CandidateID] = true
		if candidate.Submitted {
			submitted++
		}
		if candidate.Evaluated {
			evaluated++
		}
		if candidate.Used {
			used++
		}
		if candidate.Selected {
			selected++
		}
		if candidate.Recommended {
			recommended++
			recommendedIDs = append(recommendedIDs, candidate.SuggestionID)
		}
	}
	sort.Strings(recommendedIDs)
	selectedSuggestions := append([]string(nil), evaluation.SelectedSuggestions...)
	sort.Strings(selectedSuggestions)
	if !slices.Equal(recommendedIDs, selectedSuggestions) {
		t.Fatalf("recommended candidate IDs=%v, selected suggestions=%v", recommendedIDs, selectedSuggestions)
	}
	counts := outcome.Counts
	if counts.CandidatesSubmitted != submitted || counts.CandidatesEvaluated != evaluated ||
		counts.CandidatesUsed != used || counts.CandidatesSelected != selected ||
		counts.CandidatesRecommended != recommended {
		t.Fatalf("candidate counts=%+v do not match records submitted/evaluated/used/selected/recommended=%d/%d/%d/%d/%d",
			counts, submitted, evaluated, used, selected, recommended)
	}
	if counts.CandidatesGenerated < counts.CandidatesSubmitted || counts.CandidatesSubmitted < counts.CandidatesEvaluated ||
		counts.CandidatesEvaluated < counts.CandidatesSelected || counts.CandidatesSelected < counts.CandidatesRecommended {
		t.Fatalf("candidate funnel is not monotonic: %+v", counts)
	}
	switch evaluation.Status {
	case StatusEvaluatedImproved:
		if outcome.Decision != CandidateDecisionRecommended || recommended == 0 {
			t.Fatalf("improved evaluation outcome=%+v, want recommendation", outcome)
		}
	case StatusEvaluatedNoChange, StatusEvaluatedLowImprovement, StatusEvaluatedBaselineBest:
		if outcome.Decision != CandidateDecisionNotRecommended || recommended != 0 {
			t.Fatalf("non-improved evaluation outcome=%+v, want non-recommendation", outcome)
		}
	default:
		if outcome.Decision != CandidateDecisionNotEvaluable || recommended != 0 {
			t.Fatalf("not-evaluable outcome=%+v, want explicit not-evaluable decision", outcome)
		}
	}
}

func sortedGlobalCostGoldenTableNames(infos map[relation.Key]*db.TableInfo) []RelationRef {
	result := make([]RelationRef, 0, len(infos))
	for key := range infos {
		result = append(result, RelationRef{Database: key.Database, Table: key.Table})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Database != result[j].Database {
			return result[i].Database < result[j].Database
		}
		return result[i].Table < result[j].Table
	})
	return result
}

func marshalGlobalCostGoldenPublicResult(t *testing.T, result *OptimizeResult) []byte {
	t.Helper()
	normalized, err := normalizeGlobalCostGoldenValue(result)
	if err != nil {
		t.Fatalf("normalize public result: %v", err)
	}
	data, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		t.Fatalf("marshal public result: %v", err)
	}
	return append(data, '\n')
}

func globalCostWhatIfGoldenUpdateCommand(caseName string) string {
	return fmt.Sprintf("go test ./pkg/mysql/optimizer -run '^TestGlobalCostWhatIfGolden/%s$' -count=1 -update-global-cost-golden", caseName)
}
