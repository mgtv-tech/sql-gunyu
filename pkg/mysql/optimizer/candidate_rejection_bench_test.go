package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func BenchmarkCandidateRejectionDiagnostics(b *testing.B) {
	candidate := &globalIndexCandidate{SuggestionID: "A", Index: db.NewVirtualIndex("items", "idx_a", []string{"a"}, &db.IndexStats{})}
	plan := &cost.QueryPlanEstimate{Valid: true, TotalCost: 100, PlanDigest: "baseline"}
	evaluations := []globalCandidateSearchEvaluation{{Candidate: candidate, Valid: true, Plan: plan}}
	ctx := &AnalyzeContext{Language: "en"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(buildWhatIfRejectedSuggestions(ctx, plan, plan, evaluations, nil, nil, 10, false)) != 1 {
			b.Fatal("missing rejection")
		}
	}
}
