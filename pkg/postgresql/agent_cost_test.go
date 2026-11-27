package postgresql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestAgentUsesHypoPGRequestIdentityForWholeQueryWhatIf(t *testing.T) {
	const sql = "SELECT payload FROM public.items WHERE id=1"
	agent, identity, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	fake := &fakeHypoPGProvider{result: &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:      analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST", CatalogStatisticsDigest: identity.SnapshotDigest},
		Baseline:      &analysis.CostEstimate{Cost: 100, OutputRows: 5},
		Candidates:    []analysis.CandidateCost{{ID: "idx_items_id", Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 20, OutputRows: 7}}},
	}}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), sql, identity, candidates)
	if err != nil || got != fake.result || fake.calls != 1 {
		t.Fatalf("what-if = %+v, calls = %d, err = %v", got, fake.calls, err)
	}
	req := fake.request
	if req.SQL != sql || req.Identity != identity || req.Profile != "postgresql/17/v1" || req.ServerVersion != "17.10" || len(req.Candidates) != 1 || req.Candidates[0].Suggestion.ID != "PG.INDEX.idx_items_id" {
		t.Fatalf("provider request lost identity or design: %+v", req)
	}
	report := agent.buildReport(&analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete, WhatIf: got}, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Evaluations) != 1 {
		t.Fatal("report lost candidate comparison")
	}
	eval := report.Assessment.Evaluations[0]
	if eval.Comparison == nil || eval.Baseline == nil || eval.Candidate == nil || eval.Baseline.Context.Provider != got.Provider || eval.Baseline.Context.ModelIdentity.CatalogStatisticsDigest != identity.SnapshotDigest || eval.Baseline.Plan.Summary.TotalCost != got.Baseline.Cost {
		t.Fatalf("report changed comparison or model identity: %+v", eval)
	}
}
