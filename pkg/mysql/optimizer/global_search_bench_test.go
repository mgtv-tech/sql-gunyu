package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

func BenchmarkGlobalSearchDecisions(b *testing.B) {
	// This fixed backend workload measures search bookkeeping, not model calibration.
	for _, greedy := range []bool{false, true} {
		name := "exhaustive"
		if greedy {
			name = "greedy"
		}
		b.Run(name, func(b *testing.B) {
			a, c := searchDecisionCandidates()
			groups := []globalCandidateGroup{{IssueID: "IA", Candidates: []*globalIndexCandidate{a}}, {IssueID: "IB", Candidates: []*globalIndexCandidate{c}}}
			config := DefaultOptimizationConfig()
			if greedy {
				config.MaxGlobalCandidates = 1
			}
			backend := &searchDecisionBackend{}
			design := cost.NewPhysicalDesign(nil)
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000}
			b.ReportAllocs()
			b.ResetTimer()
			var r globalSearchResult
			for i := 0; i < b.N; i++ {
				r = searchBestGlobalDesign(context.Background(), backend, nil, design, nil, groups, config, before)
			}
			b.ReportMetric(float64(backend.calls)/float64(b.N), "calls/op")
			b.ReportMetric(float64(r.SearchSummary.DesignsAttempted), "designs/op")
		})
	}
}
