package native_hypopg

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

type fakeFactory struct {
	session *fakeSession
	err     error
}

func (factory *fakeFactory) Acquire(context.Context) (Session, error) {
	if factory.err != nil {
		return nil, factory.err
	}
	return factory.session, nil
}

type fakeSession struct {
	calls       []string
	extension   Extension
	probeErr    error
	resetErrAt  int
	resetCount  int
	explainCost []float64
	discarded   bool
	released    bool
}

func (session *fakeSession) Probe(context.Context) (Extension, error) {
	session.calls = append(session.calls, "probe")
	return session.extension, session.probeErr
}
func (session *fakeSession) Begin(context.Context) error {
	session.calls = append(session.calls, "begin")
	return nil
}
func (session *fakeSession) Reset(context.Context, Extension) error {
	session.resetCount++
	session.calls = append(session.calls, "reset")
	if session.resetCount == session.resetErrAt {
		return errors.New("reset failed")
	}
	return nil
}
func (session *fakeSession) Explain(_ context.Context, sql, version string) (*pgexplain.NativePlan, error) {
	session.calls = append(session.calls, "explain:"+sql+":"+version)
	if len(session.explainCost) == 0 {
		return nil, errors.New("no fake explain cost")
	}
	cost := session.explainCost[0]
	session.explainCost = session.explainCost[1:]
	return &pgexplain.NativePlan{Version: version, Root: &pgexplain.PlanNode{NodeType: "Seq Scan", Known: true, TotalCost: cost, PlanRows: 1}}, nil
}
func (session *fakeSession) CreateIndex(_ context.Context, _ Extension, ddl string) (uint32, string, error) {
	session.calls = append(session.calls, "create:"+ddl)
	return 9000, "hypothetical", nil
}
func (session *fakeSession) Rollback(context.Context) error {
	session.calls = append(session.calls, "rollback")
	return nil
}
func (session *fakeSession) Release() error {
	session.calls = append(session.calls, "release")
	session.released = true
	return nil
}
func (session *fakeSession) Discard() error {
	session.calls = append(session.calls, "discard")
	session.discarded = true
	return nil
}

func TestNativeProviderUsesOneSessionForBaselineSinglesAndCombination(t *testing.T) {
	session := &fakeSession{
		extension:   Extension{Schema: "extensions", Version: "1.4.2"},
		explainCost: []float64{100, 40, 60, 20},
	}
	provider := NewProvider(&fakeFactory{session: session})
	result, err := provider.Evaluate(context.Background(), Request{
		SQL: "SELECT payload FROM public.items WHERE a = 1 AND b = 2", Profile: "postgresql/17/v1", ServerVersion: "17.10",
		Identity:   pgdb.PlanningIdentity{Profile: "postgresql/17/v1", DatabaseOID: 7, EffectiveRoleOID: 11, SearchPathDigest: "search", RLSContextDigest: "rls", PlannerSettingsDigest: "settings", SnapshotDigest: "stats"},
		Candidates: []pgoptimizer.IndexCandidate{safeCandidate("idx_items_b", "b"), safeCandidate("idx_items_a", "a")}, MaxCombinations: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || result.ModelIdentity.ExtensionVersion != "1.4.2" || result.ModelIdentity.Unit != "POSTGRESQL_NATIVE_COST" || result.Scope != analysis.CostScopeWholeQuery {
		t.Fatalf("identity=%#v", result)
	}
	if result.Baseline.Cost != 100 || len(result.Candidates) != 3 || result.Candidates[0].Estimate.Cost != 20 || !reflect.DeepEqual(result.SelectedSuggestions, []string{"PG.INDEX.idx_items_a", "PG.INDEX.idx_items_b"}) {
		t.Fatalf("evaluation=%#v", result)
	}
	if !session.released || session.discarded {
		t.Fatalf("session lifecycle calls=%v", session.calls)
	}
	if session.resetCount != 5 { // initial, two singles, one combination, cleanup
		t.Fatalf("reset count=%d calls=%v", session.resetCount, session.calls)
	}
	if session.calls[0] != "probe" || session.calls[1] != "begin" || !strings.HasPrefix(session.calls[3], "explain:") {
		t.Fatalf("unexpected session ordering: %v", session.calls)
	}
}

func TestUnsupportedCandidateIsSkippedWithoutInternalMixing(t *testing.T) {
	session := &fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: []float64{100}}
	unsafe := safeCandidate("idx_unsafe", "payload")
	unsafe.Safe = false
	unsafe.Reason = "expression semantics unavailable"
	unsafe.Suggestion.Action = nil
	result, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{
		SQL: "SELECT payload FROM public.items", Profile: "postgresql/16/v1", ServerVersion: "16.6",
		Identity: pgdb.PlanningIdentity{Profile: "postgresql/16/v1"}, Candidates: []pgoptimizer.IndexCandidate{unsafe},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != analysis.WhatIfPartial || len(result.Candidates) != 1 || result.Candidates[0].Estimate != nil || result.Candidates[0].Status != analysis.WhatIfNotEvaluable || result.Candidates[0].Reason == "" {
		t.Fatalf("unsupported candidate=%#v", result)
	}
	for _, call := range session.calls {
		if strings.HasPrefix(call, "create:") {
			t.Fatalf("unsafe candidate reached HypoPG: %v", session.calls)
		}
	}
}

func TestResetFailureDiscardsSessionAndInvalidatesNativeResult(t *testing.T) {
	session := &fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: []float64{100, 30}, resetErrAt: 3}
	result, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{
		SQL: "SELECT payload FROM public.items WHERE id=1", Profile: "postgresql/17/v1", ServerVersion: "17.10",
		Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1"}, Candidates: []pgoptimizer.IndexCandidate{safeCandidate("idx_items_id", "id")},
	})
	if err == nil || result != nil || !session.discarded || session.released {
		t.Fatalf("result=%#v err=%v calls=%v", result, err, session.calls)
	}
}

func TestProbeAndExecutionFailureReturnNoPartialNativeResult(t *testing.T) {
	for name, session := range map[string]*fakeSession{
		"probe":   {probeErr: errors.New("extension missing")},
		"explain": {extension: Extension{Schema: "public", Version: "1.4.2"}},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{SQL: "SELECT 1", Profile: "postgresql/17/v1", Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1"}})
			if err == nil || result != nil {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}
}

func safeCandidate(name, column string) pgoptimizer.IndexCandidate {
	design := pgoptimizer.CandidateDesign{
		Name: name, Schema: "public", Table: "items", AccessMethod: pgoptimizer.AccessMethodBTree,
		Keys: []pgoptimizer.IndexColumn{{Name: column, Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast}},
	}
	ddl, _ := pgoptimizer.RenderCreateIndex(design)
	return pgoptimizer.IndexCandidate{
		Design: design, Safe: true,
		Suggestion: &analysis.Suggestion{ID: "PG.INDEX." + name, Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl}},
	}
}
