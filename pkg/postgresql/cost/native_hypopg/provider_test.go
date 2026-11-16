package native_hypopg

import (
	"context"
	"errors"
	"fmt"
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
	calls          []string
	extension      Extension
	probeErr       error
	resetErrAt     int
	resetCount     int
	explainCost    []float64
	explainIndexes [][]string
	createCount    uint32
	discarded      bool
	released       bool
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
	session.createCount = 0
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
	root := &pgexplain.PlanNode{NodeType: "Seq Scan", Known: true, TotalCost: cost, PlanRows: 1}
	if len(session.explainIndexes) > 0 {
		for _, index := range session.explainIndexes[0] {
			root.Children = append(root.Children, &pgexplain.PlanNode{NodeType: "Bitmap Index Scan", Known: true, IndexName: index})
		}
		session.explainIndexes = session.explainIndexes[1:]
	}
	return &pgexplain.NativePlan{Version: version, Root: root}, nil
}
func (session *fakeSession) CreateIndex(_ context.Context, _ Extension, ddl string) (uint32, string, error) {
	session.calls = append(session.calls, "create:"+ddl)
	session.createCount++
	oid := 9000 + session.createCount
	return oid, fmt.Sprintf("<%d>btree_items", oid), nil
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
		extension:      Extension{Schema: "extensions", Version: "1.4.2"},
		explainCost:    []float64{100, 40, 60, 20},
		explainIndexes: [][]string{nil, {"<9001>btree_items"}, {"idx_real"}, {"<9001>btree_items", "<9002>btree_items", "<9002>btree_items", "idx_real"}},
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
	best := result.Candidates[0]
	if !reflect.DeepEqual(best.UsedHypotheticalIndexes, []string{"idx_items_a", "idx_items_b"}) || len(result.Candidates[2].UsedHypotheticalIndexes) != 0 || best.ModelCostRatio == nil || *best.ModelCostRatio != .2 || best.Interpretation != analysis.CostInterpretationRelativeNativePlannerCostOnly {
		t.Fatalf("native plan adoption or cost unit lost: %+v", result.Candidates)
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

func TestHypoPGDistinguishesSameNamedIndexesAcrossSchemas(t *testing.T) {
	var designs []pgoptimizer.IndexCandidate
	for _, schema := range []string{"sales", "archive"} {
		designs = append(designs, pgoptimizer.GenerateIndexCandidates(pgoptimizer.RecommendationInput{
			Table:           pgoptimizer.TableModel{Schema: schema, Name: "items", Columns: []pgoptimizer.ColumnModel{{Name: "id"}}},
			EqualityColumns: []string{"id"},
		})...)
	}
	if len(designs) != 2 || designs[0].Design.Name != designs[1].Design.Name || designs[0].Suggestion.ID == designs[1].Suggestion.ID {
		t.Fatalf("expected distinct suggestions with the same DDL name: %+v", designs)
	}
	evaluate := func(candidates []pgoptimizer.IndexCandidate) *analysis.WhatIfEvaluation {
		t.Helper()
		session := &fakeSession{
			extension:      Extension{Schema: "extensions", Version: "1.4.2"},
			explainCost:    []float64{100, 70, 60, 20},
			explainIndexes: [][]string{nil, {"<9001>btree_items"}, {"<9001>btree_items"}, {"<9002>btree_items"}},
		}
		result, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{
			SQL: "SELECT * FROM sales.items s JOIN archive.items a USING (id)", Profile: "postgresql/17/v1",
			Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1"}, Candidates: candidates, MaxCombinations: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := evaluate(designs)
	reversed := evaluate([]pgoptimizer.IndexCandidate{designs[1], designs[0]})
	if !reflect.DeepEqual(first, reversed) {
		t.Fatalf("input order changed the result: first=%+v reversed=%+v", first.Candidates, reversed.Candidates)
	}
	if len(first.Candidates) != 3 || first.Candidates[1].ID == first.Candidates[2].ID {
		t.Fatalf("expected unique single and combined scenarios: %+v", first.Candidates)
	}
	combined := first.Candidates[0]
	if len(combined.SuggestionIDs) != 2 || len(combined.UsedHypotheticalSuggestionIDs) != 1 ||
		!reflect.DeepEqual(first.SelectedSuggestions, combined.UsedHypotheticalSuggestionIDs) {
		t.Fatalf("submitted and adopted index identities were conflated: %+v", combined)
	}
}

func TestHypoPGDoesNotSelectAnUnobservedCandidate(t *testing.T) {
	session := &fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: []float64{100, 30}}
	got, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{
		SQL: "SELECT payload FROM public.items WHERE id=1", Profile: "postgresql/17/v1",
		Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1"}, Candidates: []pgoptimizer.IndexCandidate{safeCandidate("idx_items_id", "id")},
	})
	if err != nil || got == nil || len(got.Candidates) != 1 || len(got.SelectedSuggestions) != 0 || len(got.Candidates[0].UsedHypotheticalIndexes) != 0 {
		t.Fatalf("unobserved index was selected: result=%+v error=%v", got, err)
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
