package optimizer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func BenchmarkCandidateCollection(b *testing.B) {
	parts := make([]string, 8)
	for i := range parts {
		parts[i] = fmt.Sprintf("SELECT id FROM items WHERE a=%d", i)
	}
	stmt, err := parser.ParseOneStmt(strings.Join(parts, " UNION ALL "))
	if err != nil {
		b.Fatal(err)
	}
	vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("test").WithColumnProvider(globalCostColumnProvider{columns: map[string][]string{"items": {"id", "a"}}}).BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
	if err != nil {
		b.Fatal(err)
	}
	info := globalCostTableInfo("items", 100000, map[string]int64{"id": 100000, "a": 1000})
	ctx := &AnalyzeContext{VTable: vt, TableInfos: keyedTableInfos(map[string]*db.TableInfo{"items": info}), Schema: "test", OptimizationConfig: DefaultOptimizationConfig()}
	var issues []*Issue
	for i, pt := range vt.AllPhysicalTables() {
		issue := &Issue{ID: fmt.Sprintf("I%d", i), Table: "items", QueryBlockID: pt.QueryBlockID, Columns: []string{"a"}, Suggestions: []*Suggestion{{ID: fmt.Sprintf("S%d", i), Table: "items", IndexColumns: []string{"a"}, Actions: []*SugAction{{Type: SugCreateIndex}}}}}
		bindIssuesToVirtualTable([]*Issue{issue}, pt)
		issues = append(issues, issue)
	}
	b.ReportAllocs()
	b.ResetTimer()
	var groups []globalCandidateGroup
	for i := 0; i < b.N; i++ {
		groups, _, _ = collectIssueCandidates(ctx, issues, nil)
	}
	b.ReportMetric(float64(len(groups)), "physical_candidates/op")
	b.ReportMetric(float64(len(issues)), "source_occurrences/op")
}
func BenchmarkCandidateGeneration(b *testing.B) {
	for _, sql := range []struct{ name, sql string }{
		{"single", "SELECT a,b FROM items WHERE a=1 AND b>10"},
		{"join", "SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.a=1 AND i.b>10"},
		{"branches", "SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.b>10 UNION SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.a=1 AND i.b<40"},
	} {
		b.Run(sql.name, func(b *testing.B) {
			stmt, err := parser.ParseOneStmt(sql.sql)
			if err != nil {
				b.Fatal(err)
			}
			vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("test").WithColumnProvider(globalCostColumnProvider{columns: map[string][]string{"items": {"id", "order_id", "a", "b"}, "orders": {"id"}}}).BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
			if err != nil {
				b.Fatal(err)
			}
			info := globalCostTableInfo("items", 100000, map[string]int64{"id": 100000, "order_id": 1000, "a": 100, "b": 100})
			ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{OptimizationConfig: DefaultOptimizationConfig(), VTable: vt}}
			tables := vt.AllPhysicalTables()
			count := 0
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				count = 0
				ctx.CandidateFunnel = CandidateCounts{}
				for _, pt := range tables {
					if pt.GetRealNameL() == "items" {
						candidates, _ := candidateIndexesForConjuncts(ctx, pt, info, pt.WhereDNF.Conjuncts, nil)
						count += len(candidates)
					}
				}
			}
			b.ReportMetric(float64(count), "candidates/op")
		})
	}
}
