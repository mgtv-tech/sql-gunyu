package postgresql

import (
	"context"
	"errors"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pglocale "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

type fakeHypoPGProvider struct {
	result  *analysis.WhatIfEvaluation
	err     error
	calls   int
	request pgnative.Request
}

func (provider *fakeHypoPGProvider) Evaluate(_ context.Context, request pgnative.Request) (*analysis.WhatIfEvaluation, error) {
	provider.calls++
	provider.request = request
	return provider.result, provider.err
}

func TestHypoPGPreferredRetainsAdvisoryWhenUnavailable(t *testing.T) {
	agent, identity, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	catalog, err := pglocale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	agent.catalog = catalog
	for _, tc := range []struct {
		name     string
		provider *fakeHypoPGProvider
	}{
		{"probe error", &fakeHypoPGProvider{err: errors.New("extension missing")}},
		{"invalid provider", &fakeHypoPGProvider{result: &analysis.WhatIfEvaluation{Provider: analysis.CostProviderMySQLInternal}}},
		{"no provider", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent.hypoPGProvider = nil
			if tc.provider != nil {
				agent.hypoPGProvider = tc.provider
			}
			got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", identity, candidates)
			if err != nil || got == nil || got.Status != analysis.WhatIfNotEvaluable || got.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || got.Baseline != nil || len(got.Candidates) != 0 || len(got.SelectedSuggestions) != 0 {
				t.Fatalf("unavailable = %+v, err = %v", got, err)
			}
			if tc.provider != nil && tc.provider.calls != 1 {
				t.Fatalf("provider called %d times", tc.provider.calls)
			}
			if len(got.Unsupported) != 1 || got.Unsupported[0].Code != analysis.DiagnosticHypoPGUnavailable {
				t.Fatalf("unavailable diagnostic = %+v", got.Unsupported)
			}
			facts := sharedRecordedCandidateFacts(t)
			facts.WhatIf = got
			report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Assessment.Evaluations) != 1 || report.Assessment.Evaluations[0].Status != string(analysis.WhatIfNotEvaluable) || len(report.Issues) != 1 || len(report.Recommendations) != 1 || report.Issues[0].Advice.Status != "ADVISORY_ONLY" {
				t.Fatalf("unavailable evaluation or prior advisory findings lost: %+v", report)
			}
			chinese := agent.RenderResult(report, "zh")
			for _, notice := range chinese.Assessment.Limitations {
				if notice.Code == string(analysis.DiagnosticHypoPGUnavailable) {
					if notice.Message.Text != "HypoPG 不可用或评估失败，候选索引未完成成本评估。" {
						t.Fatalf("unexpected Chinese provider diagnostic: %+v", notice)
					}
					return
				}
			}
			t.Fatal("missing public provider diagnostic")
		})
	}
}

func TestHypoPGRequiredReturnsProviderErrorWithoutInternalFallback(t *testing.T) {
	agent, identity, candidates := agentWhatIfFixture(t, HypoPGRequired)
	agent.hypoPGProvider = &fakeHypoPGProvider{err: errors.New("permission denied")}
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", identity, candidates)
	if got != nil {
		t.Fatalf("required provider returned partial result: %#v", got)
	}
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrProviderUnavailable || analysisErr.Stage != analysis.StageProvider || analysisErr.Capability != analysis.CapabilityHypoPG {
		t.Fatalf("error=%T %#v", err, err)
	}
}

func TestHypoPGSuccessIsNotMixedWithInternalCosts(t *testing.T) {
	agent, identity, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	native := &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
		Baseline:      &analysis.CostEstimate{Cost: 100, Confidence: analysis.ConfidenceHigh},
	}
	fake := &fakeHypoPGProvider{result: native}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", identity, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got != native || got.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || got.ModelIdentity.Unit != "POSTGRESQL_NATIVE_COST" {
		t.Fatalf("native result was replaced or mixed: %#v", got)
	}
}

func TestHypoPGCleanupFailureIsFatalInBothModes(t *testing.T) {
	operational := errors.New("candidate EXPLAIN failed")
	reset := errors.New("session reset failed")
	for _, mode := range []HypoPGMode{HypoPGPreferred, HypoPGRequired} {
		t.Run(string(mode), func(t *testing.T) {
			agent, identity, candidates := agentWhatIfFixture(t, mode)
			agent.hypoPGProvider = &fakeHypoPGProvider{err: &pgnative.CleanupError{Cause: errors.Join(operational, reset)}}
			got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", identity, candidates)
			var typed *analysis.AnalysisError
			if got != nil || !errors.As(err, &typed) || typed.Code != analysis.ErrProviderUnavailable || typed.Capability != analysis.CapabilityHypoPG ||
				!errors.Is(err, operational) || !errors.Is(err, reset) {
				t.Fatalf("cleanup failure swallowed or exposed untrusted facts: result=%+v err=%v", got, err)
			}
		})
	}
}

func TestHypoPGDisabledNeverCallsProvider(t *testing.T) {
	agent, identity, candidates := agentWhatIfFixture(t, HypoPGDisabled)
	fake := &fakeHypoPGProvider{err: errors.New("must not be called")}
	agent.hypoPGProvider = fake
	got, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", identity, candidates)
	if err != nil || got != nil || fake.calls != 0 {
		t.Fatalf("disabled result=%#v err=%v calls=%d", got, err, fake.calls)
	}
	for _, capability := range agent.Capabilities() {
		if capability.ID == analysis.CapabilityInternalCost {
			t.Fatalf("Agent advertised the internal cost provider: %+v", capability)
		}
	}
}

func agentWhatIfFixture(t *testing.T, mode HypoPGMode) (*AnalysisAgent, pgdb.PlanningIdentity, []pgoptimizer.RelationCandidates) {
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
	return agent, identity, candidates
}
