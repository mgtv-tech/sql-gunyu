package native_hypopg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

type faultFactory struct{ session Session }

func (f faultFactory) Acquire(context.Context) (Session, error) { return f.session, nil }

type scenarioFaultSession struct {
	fakeSession
	fault             error
	createFaultAt     int
	explainFaultAt    int
	recoverErr        error
	rollbackErr       error
	cancel            context.CancelFunc
	aborted           bool
	explains, creates int
}

func (s *scenarioFaultSession) SaveCandidateScope(context.Context) error {
	s.calls = append(s.calls, "savepoint")
	return nil
}

func (s *scenarioFaultSession) RestoreCandidateScope(context.Context) error {
	s.calls = append(s.calls, "rollback to savepoint")
	s.aborted = false
	return s.recoverErr
}

func (s *scenarioFaultSession) Rollback(ctx context.Context) error {
	s.aborted = false
	if err := ctx.Err(); err != nil {
		return err // Cleanup must use its own context.
	}
	s.fakeSession.Rollback(ctx)
	return s.rollbackErr
}

func (s *scenarioFaultSession) Reset(ctx context.Context, ext Extension) error {
	if s.aborted {
		return fmt.Errorf("reset attempted in aborted transaction")
	}
	return s.fakeSession.Reset(ctx, ext)
}

func (s *scenarioFaultSession) Explain(ctx context.Context, sql, version string) (*pgexplain.NativePlan, error) {
	s.explains++
	if s.explains == s.explainFaultAt {
		s.aborted = true
		if s.cancel != nil {
			s.cancel()
		}
		return nil, s.fault
	}
	if s.aborted {
		return nil, fmt.Errorf("EXPLAIN attempted in aborted transaction")
	}
	return s.fakeSession.Explain(ctx, sql, version)
}

func (s *scenarioFaultSession) CreateIndex(ctx context.Context, ext Extension, ddl string) (uint32, string, error) {
	s.creates++
	if s.creates == s.createFaultAt {
		s.aborted = true
		return 0, "", s.fault
	}
	return s.fakeSession.CreateIndex(ctx, ext, ddl)
}

func TestHypoPGPartialScenarioFailure(t *testing.T) {
	a, b, c := safeCandidate("a", "a"), safeCandidate("b", "b"), safeCandidate("c", "c")
	d := safeCandidate("d", "d")
	create := &pgconn.PgError{Code: "0A000", Message: "unsupported hypothetical index"}
	explain := &pgconn.PgError{Code: "42703", Message: "candidate EXPLAIN failed"}
	timeout := &pgconn.PgError{Code: "57014", Message: "statement timeout"}
	cleanup := errors.New("cleanup fault")
	for _, tc := range []struct {
		name, reason                 string
		createAt, explainAt, resetAt int
		fault, recover, rollback     error
		costs                        []float64
		wantExplains                 int
		cancel, discard              bool
	}{
		{name: "create", reason: "HYPOPG_CREATE_INDEX_FAILED", createAt: 2, fault: create, costs: []float64{100, 70, 60}, wantExplains: 3},
		{name: "explain", reason: "HYPOPG_CANDIDATE_EXPLAIN_FAILED", explainAt: 3, fault: explain, costs: []float64{100, 70, 60}, wantExplains: 4},
		{name: "server_timeout", reason: "HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED", explainAt: 3, fault: timeout, costs: []float64{100, 70}, wantExplains: 3},
		{name: "caller_cancelled", reason: "HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED", explainAt: 3, fault: context.Canceled, costs: []float64{100, 70}, wantExplains: 3, cancel: true},
		{name: "savepoint_rollback_failed", explainAt: 3, fault: explain, recover: cleanup, costs: []float64{100, 70}, wantExplains: 3, discard: true},
		{name: "final_rollback_failed", explainAt: 3, fault: explain, rollback: cleanup, costs: []float64{100, 70, 60}, wantExplains: 4, discard: true},
		{name: "final_reset_failed", explainAt: 3, fault: explain, resetAt: 5, costs: []float64{100, 70, 60}, wantExplains: 4, discard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &scenarioFaultSession{
				fakeSession: fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: slices.Clone(tc.costs),
					explainIndexes: [][]string{nil, {"<9001>btree_items"}}, resetErrAt: tc.resetAt},
				fault: tc.fault, createFaultAt: tc.createAt, explainFaultAt: tc.explainAt, recoverErr: tc.recover, rollbackErr: tc.rollback,
			}
			if tc.cancel {
				s.cancel = cancel
			}
			result, err := NewProvider(faultFactory{s}).Evaluate(ctx, Request{
				SQL: "SELECT a FROM public.items", Candidates: []pgoptimizer.IndexCandidate{d, c, b, a}, MaxCandidates: 3, MaxCombinations: -1,
			})
			if !errors.Is(err, tc.fault) || s.explains != tc.wantExplains || s.discarded != tc.discard || s.released == tc.discard {
				t.Fatalf("unexpected lifecycle: result=%+v err=%v calls=%v", result, err, s.calls)
			}
			if tc.discard {
				var cleanupFailure *CleanupError
				if result != nil || !errors.As(err, &cleanupFailure) || tc.resetAt == 0 && !errors.Is(err, cleanup) ||
					tc.resetAt != 0 && !strings.Contains(err.Error(), "reset failed") {
					t.Fatalf("cleanup failure leaked native evidence or lost cause: result=%+v err=%v", result, err)
				}
				return
			}
			if result == nil || result.Status != analysis.WhatIfPartial || result.Baseline.Cost != 100 || len(result.Candidates) != 4 ||
				!slices.Equal(result.SelectedSuggestions, []string{a.Suggestion.ID}) {
				t.Fatalf("prior adopted comparison lost: %+v", result)
			}
			outcomes := map[string]analysis.CandidateCost{}
			for _, attempt := range result.Candidates {
				outcomes[attempt.SuggestionIDs[0]] = attempt
			}
			failed := outcomes[b.Suggestion.ID]
			if failed.Estimate != nil || failed.Status != analysis.WhatIfFailed || failed.Reason != tc.reason {
				t.Fatalf("missing attempted failure: %+v", failed)
			}
			if skipped := outcomes[d.Suggestion.ID]; skipped.Status != analysis.WhatIfNotEvaluated || skipped.Reason != "SEARCH_INCOMPLETE" {
				t.Fatalf("failed attempt changed the budget: %+v", skipped)
			}
			last := outcomes[c.Suggestion.ID]
			if tc.wantExplains == 4 || tc.createAt != 0 {
				if last.Estimate == nil || last.Estimate.Cost != 60 || !slices.Contains(s.calls, "rollback to savepoint") {
					t.Fatalf("recovery did not evaluate the next design on the original snapshot: %+v calls=%v", last, s.calls)
				}
			} else if last.Status != analysis.WhatIfNotEvaluated || last.Reason != "HYPOPG_EVALUATION_INTERRUPTED" {
				t.Fatalf("unattempted design appeared evaluated: %+v", last)
			}
			if strings.Count(strings.Join(s.calls, ","), "begin") != 1 {
				t.Fatalf("compared across transactions: %v", s.calls)
			}
		})
	}
}

func TestHypoPGPairFailureKeepsIndependentEvidence(t *testing.T) {
	a, b, c := safeCandidate("a", "a"), safeCandidate("b", "b"), safeCandidate("c", "c")
	fault := &pgconn.PgError{Code: "0A000", Message: "unsupported hypothetical index"}
	s := &scenarioFaultSession{
		fakeSession: fakeSession{
			extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: []float64{100, 70, 100, 100, 30},
			explainIndexes: [][]string{nil, {"<9001>btree_items"}, nil, nil, {"<9002>btree_items"}},
		},
		fault: fault, createFaultAt: 5, // The second member of (a,b).
	}
	result, err := NewProvider(faultFactory{s}).Evaluate(context.Background(), Request{
		SQL: "SELECT a FROM public.items", Candidates: []pgoptimizer.IndexCandidate{c, b, a}, MaxCombinations: 2,
	})
	if !errors.Is(err, fault) || result == nil || result.Status != analysis.WhatIfPartial ||
		s.creates != 7 || s.explains != 5 || !s.released || s.discarded || len(result.Candidates) != 5 ||
		!slices.Equal(result.SelectedSuggestions, []string{c.Suggestion.ID}) {
		t.Fatalf("pair failure lost prior results or prevented the next pair: result=%+v err=%v calls=%v", result, err, s.calls)
	}
	var failedPair, completedSingle bool
	for _, attempt := range result.Candidates {
		switch {
		case slices.Equal(attempt.SuggestionIDs, []string{a.Suggestion.ID, b.Suggestion.ID}):
			failedPair = true
			if attempt.Status != analysis.WhatIfFailed || attempt.Reason != "HYPOPG_CREATE_INDEX_FAILED" ||
				attempt.Estimate != nil || !slices.Equal(attempt.CreatedHypotheticalSuggestionIDs, []string{a.Suggestion.ID}) {
				t.Fatalf("failed pair lost exact applied actions: %+v", attempt)
			}
		case slices.Equal(attempt.SuggestionIDs, []string{a.Suggestion.ID}):
			completedSingle = true
			if attempt.Status != analysis.WhatIfComplete || attempt.Estimate == nil || attempt.Estimate.Cost != 70 ||
				!slices.Equal(attempt.UsedHypotheticalSuggestionIDs, []string{a.Suggestion.ID}) {
				t.Fatalf("pair failure overwrote independent evaluation: %+v", attempt)
			}
		}
	}
	if !failedPair || !completedSingle {
		t.Fatal("missing independent or combination scenario")
	}
}

func BenchmarkHypoPGScenarioSearch(b *testing.B) {
	for _, n := range []int{2, 8} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			candidates := make([]pgoptimizer.IndexCandidate, n)
			for i := range candidates {
				name := fmt.Sprintf("col%d", i)
				candidates[i] = safeCandidate(name, name)
			}
			pairs := min(2, n*(n-1)/2)
			costs := make([]float64, 1+n+pairs)
			for i := range costs {
				costs[i] = 100
			}
			request := Request{SQL: "SELECT a FROM public.items", Candidates: candidates}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				session := &scenarioFaultSession{fakeSession: fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, explainCost: costs}}
				result, err := NewProvider(faultFactory{session}).Evaluate(ctx, request)
				if err != nil || len(result.Candidates) != n+pairs {
					b.Fatalf("incomplete search: %v", err)
				}
			}
		})
	}
}
