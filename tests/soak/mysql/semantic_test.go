//go:build soak

package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func semanticFixture(id string, cost float64, target string) any {
	return map[string]any{"objects": []any{map[string]any{"id": id, "kind": "INDEX", "columns": []any{"city"}, "cost": cost, "target": target}}, "reference": id}
}
func encoded(v any) string { b, _ := json.Marshal(canonicalIDs(v)); return string(b) }
func TestCanonicalIDsPreserveSemanticChanges(t *testing.T) {
	a := encoded(semanticFixture("SUG012", 10, "users"))
	if a != encoded(semanticFixture("SUG9000", 10, "users")) {
		t.Fatal("invocation ID changed semantic digest")
	}
	if a == encoded(semanticFixture("SUG012", 11, "users")) {
		t.Fatal("cost change hidden")
	}
	if a == encoded(semanticFixture("SUG012", 10, "orders")) {
		t.Fatal("target change hidden")
	}
}
func TestCanonicalIDsPreserveReferenceChanges(t *testing.T) {
	a := map[string]any{"objects": []any{map[string]any{"id": "a", "name": "users"}, map[string]any{"id": "b", "name": "orders"}}, "target": "a"}
	before := encoded(a)
	a["target"] = "b"
	if before == encoded(a) {
		t.Fatal("reference change hidden")
	}
}

func TestCanonicalIDsRepeatedDefinitionsAreDeterministic(t *testing.T) {
	v := map[string]any{"first": map[string]any{"id": "shared", "name": "users"}, "second": map[string]any{"id": "shared", "name": "users", "detail": "catalog"}, "target": "shared"}
	want := encoded(v)
	for i := 0; i < 100; i++ {
		if encoded(v) != want {
			t.Fatal("duplicate object definitions changed canonical identity")
		}
	}
}

func floatPtr(v float64) *float64 { return &v }

func canaryTestReport(statsID, snapID string, baseCost, candCost float64, targetTableID string, swapActions bool) *analysis.AnalyzeResult {
	ratio := candCost / baseCost
	act1 := analysis.RecommendedAction{
		ID:     "action/1",
		Kind:   "INDEX",
		Target: analysis.SQLTarget{TableID: targetTableID},
		Definition: analysis.ActionPayload{
			Index: &analysis.IndexDefinition{
				Name: "idx_logs_user_level",
				Keys: []analysis.IndexKeyPart{
					{Column: "user_id", Direction: "ASC"},
					{Column: "level", Direction: "ASC"},
				},
			},
		},
		Execution: analysis.ActionExecution{Availability: "AVAILABLE"},
	}
	act2 := analysis.RecommendedAction{
		ID:     "action/2",
		Kind:   "INDEX",
		Target: analysis.SQLTarget{TableID: "table/orders"},
		Definition: analysis.ActionPayload{
			Index: &analysis.IndexDefinition{
				Name: "idx_orders_user_status",
				Keys: []analysis.IndexKeyPart{
					{Column: "user_id", Direction: "ASC"},
					{Column: "status", Direction: "ASC"},
				},
			},
		},
		Execution: analysis.ActionExecution{Availability: "AVAILABLE"},
	}
	actions := []analysis.RecommendedAction{act1, act2}
	if swapActions {
		actions = []analysis.RecommendedAction{act2, act1}
	}
	return &analysis.AnalyzeResult{
		SchemaVersion: analysis.ReportSchemaVersion,
		Summary:       analysis.AnalysisSummary{Status: analysis.AnalysisStatusPartial},
		Tables: []analysis.TableSnapshot{
			{
				ID:         "table/logs",
				Identity:   analysis.RelationIdentity{Schema: "test", Name: "gc_logs"},
				Statistics: analysis.TableStatistics{SnapshotID: snapID + "-logs"},
			},
			{
				ID:         "table/orders",
				Identity:   analysis.RelationIdentity{Schema: "test", Name: "gc_orders"},
				Statistics: analysis.TableStatistics{SnapshotID: snapID + "-orders"},
			},
		},
		Issues: []*analysis.Issue{
			{
				ID: "issue/1", Rule: "table_index", Code: "FULL_TABLE_SCAN", Type: "FULL_TABLE_SCAN",
				Schema: "test", Table: "gc_logs", Clause: "WHERE",
				Targets: []analysis.SQLTarget{{TableID: "table/logs", Columns: []string{"level", "user_id"}, QueryBlockID: "1"}},
			},
		},
		Recommendations: []analysis.Recommendation{
			{
				ID:       "rec/1",
				Kind:     "INDEX",
				Decision: analysis.RecommendationDecision{Outcome: "RECOMMEND", Code: "POLICY_PASSED"},
				Actions:  actions,
			},
		},
		Assessment: analysis.AssessmentReport{
			NativePlan: &analysis.NativePlanReport{
				Provider: "MYSQL_NATIVE",
				Summary: analysis.NativeExplainSummary{
					Relations: []analysis.NativeRelationAccess{
						{Schema: "test", Relation: "gc_logs", Alias: "l", NativeMethod: "ALL"},
						{Schema: "test", Relation: "gc_orders", Alias: "o", NativeMethod: "ref", IndexUsed: "idx_user"},
					},
				},
			},
			Candidates: []analysis.CandidateReport{
				{ID: "candidate/1", Kind: "INDEX"},
			},
			Evaluations: []analysis.EvaluationReport{
				{
					ID:     "eval/1",
					Status: "COMPLETE",
					Baseline: &analysis.EvaluationAlternative{
						Status: "AVAILABLE",
						Context: analysis.EvaluationContext{
							StatisticsIdentity: statsID,
						},
						Plan: &analysis.EstimatedPlan{
							Summary: analysis.PlanSummary{RootOperator: "NESTED_LOOP", TotalCost: baseCost},
						},
						UsedIndexes: []string{"idx_user"},
					},
					Candidate: &analysis.EvaluationAlternative{
						Status: "AVAILABLE",
						Context: analysis.EvaluationContext{
							StatisticsIdentity: statsID,
						},
						Plan: &analysis.EstimatedPlan{
							Summary: analysis.PlanSummary{RootOperator: "NESTED_LOOP", TotalCost: candCost},
						},
						UsedIndexes: []string{"idx_logs_user_level", "idx_orders_user_status"},
					},
					Comparison: &analysis.EvaluationComparison{
						Status: "COMPARABLE",
						Cost:   &analysis.RelativeModelCost{ModelCostRatio: floatPtr(ratio)},
					},
				},
			},
		},
	}
}

func TestCanaryGateASameSnapshotExact(t *testing.T) {
	base := canaryTestReport("stats-v1", "snap-1", 1000, 100, "table/logs", false)
	same := canaryTestReport("stats-v1", "snap-1", 1000, 100, "table/logs", false)

	sigBase := extractCanarySignature(base)
	sigSame := extractCanarySignature(same)
	if !slices.Equal(sigBase.StatisticsIdentities, sigSame.StatisticsIdentities) {
		t.Fatalf("expected matching StatisticsIdentities: %v vs %v", sigBase.StatisticsIdentities, sigSame.StatisticsIdentities)
	}
	if sigBase.ExactDigest != sigSame.ExactDigest {
		t.Fatalf("identical reports produced different Gate A digests: %s vs %s", sigBase.ExactDigest, sigSame.ExactDigest)
	}

	// Changing candidate ID under the same snapshot must fail Gate A.
	changedID := canaryTestReport("stats-v1", "snap-1", 1000, 100, "table/logs", false)
	changedID.Assessment.Candidates[0].ID = "candidate/999"
	sigChangedID := extractCanarySignature(changedID)
	if sigBase.ExactDigest == sigChangedID.ExactDigest {
		t.Fatal("Gate A hid a candidate ID change under the same snapshot")
	}

	// Swapping action order under the same snapshot must fail Gate A.
	swapped := canaryTestReport("stats-v1", "snap-1", 1000, 100, "table/logs", true)
	sigSwapped := extractCanarySignature(swapped)
	if sigBase.ExactDigest == sigSwapped.ExactDigest {
		t.Fatal("Gate A hid an action order swap under the same snapshot")
	}
}

func TestCanaryGateBCrossResampleSemanticStability(t *testing.T) {
	base := extractCanarySignature(canaryTestReport("stats-v1", "snap-1", 1000, 100, "table/logs", false))

	t.Run("small sampling jitter passes Gate B", func(t *testing.T) {
		actual := extractCanarySignature(canaryTestReport("stats-v2", "snap-2", 1050, 106, "table/logs", false))
		if slices.Equal(base.StatisticsIdentities, actual.StatisticsIdentities) {
			t.Fatal("expected distinct StatisticsIdentities for resample")
		}
		diffs, metrics := compareCanaryCrossResample(base, actual)
		if len(diffs) != 0 {
			t.Fatalf("expected Gate B pass for <10%% cost jitter, got diffs: %v", diffs)
		}
		if changed, _ := metrics["snapshot_id_changed"].(bool); !changed {
			t.Fatalf("expected snapshot_id_changed=true, got %+v", metrics)
		}
	})

	t.Run("target table flip gc_logs to gc_orders fails Gate B", func(t *testing.T) {
		actual := extractCanarySignature(canaryTestReport("stats-v2", "snap-2", 1020, 102, "table/orders", false))
		diffs, _ := compareCanaryCrossResample(base, actual)
		if len(diffs) == 0 || !strings.Contains(strings.Join(diffs, ";"), "gc_orders") {
			t.Fatalf("expected target flip diff mentioning gc_orders, got %v", diffs)
		}
	})

	t.Run("swapped action order fails Gate B", func(t *testing.T) {
		actual := extractCanarySignature(canaryTestReport("stats-v2", "snap-2", 1020, 102, "table/logs", true))
		diffs, _ := compareCanaryCrossResample(base, actual)
		if len(diffs) == 0 {
			t.Fatal("expected Gate B failure when recommendation action order swaps")
		}
	})

	t.Run("native plan diff fails Gate B", func(t *testing.T) {
		r := canaryTestReport("stats-v2", "snap-2", 1020, 102, "table/logs", false)
		r.Assessment.NativePlan.Summary.Relations[0].NativeMethod = "range"
		diffs, _ := compareCanaryCrossResample(base, extractCanarySignature(r))
		if len(diffs) == 0 || !strings.Contains(strings.Join(diffs, ";"), "native_plan") {
			t.Fatalf("expected native_plan diff, got %v", diffs)
		}
	})

	t.Run("issue diff fails Gate B", func(t *testing.T) {
		r := canaryTestReport("stats-v2", "snap-2", 1020, 102, "table/logs", false)
		r.Issues = nil
		diffs, _ := compareCanaryCrossResample(base, extractCanarySignature(r))
		if len(diffs) == 0 || !strings.Contains(strings.Join(diffs, ";"), "issues") {
			t.Fatalf("expected issues diff, got %v", diffs)
		}
	})

	t.Run("3x cost drift fails Gate B", func(t *testing.T) {
		actual := extractCanarySignature(canaryTestReport("stats-v2", "snap-2", 3000, 300, "table/logs", false))
		diffs, _ := compareCanaryCrossResample(base, actual)
		if len(diffs) == 0 || !strings.Contains(strings.Join(diffs, ";"), "cost_drift") {
			t.Fatalf("expected cost_drift diff for 3x drift, got %v", diffs)
		}
	})

	t.Run("cost direction reversal fails Gate B", func(t *testing.T) {
		actual := extractCanarySignature(canaryTestReport("stats-v2", "snap-2", 1000, 1050, "table/logs", false))
		diffs, _ := compareCanaryCrossResample(base, actual)
		if len(diffs) == 0 || !strings.Contains(strings.Join(diffs, ";"), "cost_direction") {
			t.Fatalf("expected cost_direction diff, got %v", diffs)
		}
	})
}
