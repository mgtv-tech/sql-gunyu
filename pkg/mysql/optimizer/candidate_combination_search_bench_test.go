package optimizer

import (
	"context"
	"fmt"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func BenchmarkComplementaryIndexSearch(b *testing.B) {
	for _, n := range []int{2, 8, 16} {
		b.Run(fmt.Sprintf("candidates_%d", n), func(b *testing.B) {
			groups := []globalCandidateGroup{{IssueID: "shared"}}
			for i := 0; i < n; i++ {
				a, _ := searchDecisionCandidates()
				a.SuggestionID = fmt.Sprintf("C%02d", i)
				a.Columns = []string{fmt.Sprintf("c%d", i)}
				a.Index = db.NewVirtualIndex("items", fmt.Sprintf("idx_%d", i), a.Columns, &db.IndexStats{})
				groups[0].Candidates = append(groups[0].Candidates, a)
			}
			backend := &searchDecisionBackend{}
			config := DefaultOptimizationConfig()
			config.MaxGlobalDesigns = 128
			baseline := cost.NewPhysicalDesign(nil)
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000}
			var r globalSearchResult
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r = searchBestGlobalDesign(context.Background(), backend, nil, baseline, nil, groups, config, before)
			}
			b.ReportMetric(float64(backend.calls)/float64(b.N), "calls/op")
			b.ReportMetric(float64(r.DesignCacheHits), "memo_hits/op")
			b.ReportMetric(float64(r.SearchSummary.DesignsAttempted), "designs/op")
		})
	}
}
