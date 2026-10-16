package postgresql

import (
	"context"
	"errors"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgnative "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

type fakeHypoPGProvider struct {
	result *analysis.WhatIfEvaluation
	err    error
	calls  int
}

func (provider *fakeHypoPGProvider) Evaluate(context.Context, pgnative.Request) (*analysis.WhatIfEvaluation, error) {
	provider.calls++
	return provider.result, provider.err
}

func TestHypoPGPreferredFallsBackByRecomputingInternalBaseline(t *testing.T) {
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	fake := &fakeHypoPGProvider{err: errors.New("extension missing")}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 || got.Provider != analysis.CostProviderPostgreSQLInternal || got.Status != analysis.WhatIfPartial {
		t.Fatalf("fallback=%#v calls=%d", got, fake.calls)
	}
	found := false
	for _, warning := range got.Warnings {
		if warning.Code == analysis.DiagnosticProviderFallback {
			found = true
		}
	}
	if !found {
		t.Fatalf("fallback warning missing: %#v", got.Warnings)
	}
}

func TestHypoPGRequiredReturnsProviderErrorWithoutInternalFallback(t *testing.T) {
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGRequired)
	agent.hypoPGProvider = &fakeHypoPGProvider{err: errors.New("permission denied")}
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if got != nil {
		t.Fatalf("required provider returned partial result: %#v", got)
	}
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrProviderUnavailable || analysisErr.Stage != analysis.StageProvider || analysisErr.Capability != analysis.CapabilityHypoPG {
		t.Fatalf("error=%T %#v", err, err)
	}
}

func TestHypoPGSuccessIsNotMixedWithInternalCosts(t *testing.T) {
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	native := &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
		Baseline:      &analysis.CostEstimate{Cost: 100, Confidence: analysis.ConfidenceHigh},
	}
	fake := &fakeHypoPGProvider{result: native}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got != native || got.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || got.ModelIdentity.Unit != "POSTGRESQL_NATIVE_COST" {
		t.Fatalf("native result was replaced or mixed: %#v", got)
	}
}

func TestHypoPGDisabledNeverCallsProvider(t *testing.T) {
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGDisabled)
	fake := &fakeHypoPGProvider{err: errors.New("must not be called")}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if err != nil || got.Provider != analysis.CostProviderPostgreSQLInternal || fake.calls != 0 {
		t.Fatalf("disabled result=%#v err=%v calls=%d", got, err, fake.calls)
	}
}

func agentWhatIfFixture(t *testing.T, mode HypoPGMode) (*AnalysisAgent, pgdb.PlanningContext, pgdb.PlanningIdentity, *pgexplain.NativePlan, []*pgdb.Relation, []pgoptimizer.RelationCandidates) {
	t.Helper()
	options := defaultAgentOptions()
	options.agentConfig.OptimizationConfig.HypoPGMode = mode
	agent, err := newAnalysisAgentForVersion(options, "17.10", 170010)
	if err != nil {
		t.Fatal(err)
	}
	planning := pgdb.PlanningContext{ServerVersionNum: 170010, ServerVersion: "17.10", DatabaseOID: 7, EffectiveRoleOID: 11}
	relation := &pgdb.Relation{OID: 42, Schema: "public", Name: "items", Pages: 100, Tuples: 10000, Columns: []pgdb.Column{{Name: "id"}, {Name: "payload"}}, Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8}, {Column: "payload", AverageWidth: 32}}}
	design := pgoptimizer.CandidateDesign{Name: "idx_items_id", Schema: "public", Table: "items", AccessMethod: pgoptimizer.AccessMethodBTree, Keys: []pgoptimizer.IndexColumn{{Name: "id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast}}, Include: []string{"payload"}}
	ddl, _ := pgoptimizer.RenderCreateIndex(design)
	candidates := []pgoptimizer.RelationCandidates{{Relation: relation, Candidates: []pgoptimizer.IndexCandidate{{Design: design, Safe: true, Suggestion: &analysis.Suggestion{ID: "PG.INDEX.idx_items_id", Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl}}}}}}
	identity := planning.Identity(agent.profile.ID, pgdb.SnapshotDigest([]*pgdb.Relation{relation}))
	plan := &pgexplain.NativePlan{Version: "17.10", Root: &pgexplain.PlanNode{NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 1, Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "id=1"}}}}
	return agent, planning, identity, plan, []*pgdb.Relation{relation}, candidates
}
