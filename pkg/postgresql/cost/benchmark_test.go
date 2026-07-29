package cost

import (
	"fmt"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

func BenchmarkEvaluateInternalWholeQuery(b *testing.B) {
	benchmarks := []struct {
		name    string
		request InternalRequest
	}{
		{name: "single_relation", request: canonicalRequest()},
		{name: "three_way_join", request: benchmarkThreeWayJoin()},
		{name: "shared_cte", request: benchmarkSharedCTE()},
		{name: "window_ordering", request: benchmarkWindowOrdering()},
		{name: "maximum_candidate_set", request: benchmarkMaximumCandidates()},
	}
	for _, benchmark := range benchmarks {
		b.Run(benchmark.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if result := EvaluateInternal(benchmark.request); result.Baseline == nil {
					b.Fatal("baseline is nil")
				}
			}
		})
	}
}

func benchmarkThreeWayJoin() InternalRequest {
	request := canonicalRequest()
	accounts := benchmarkRelation(43, "accounts")
	events := benchmarkRelation(44, "events")
	request.Relations = append(request.Relations, accounts, events)
	request.Plan.Root = &pgexplain.PlanNode{Path: "0", NodeType: "Hash Join", Known: true, PlanRows: 10, PlanWidth: 64, Children: []*pgexplain.PlanNode{
		{Path: "0.0", NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 10, PlanWidth: 32},
		{Path: "0.1", NodeType: "Nested Loop", Known: true, PlanRows: 100, PlanWidth: 32, Children: []*pgexplain.PlanNode{
			{Path: "0.1.0", NodeType: "Seq Scan", Known: true, RelationOID: 43, Schema: "public", Relation: "accounts", PlanRows: 100, PlanWidth: 16},
			{Path: "0.1.1", NodeType: "Seq Scan", Known: true, RelationOID: 44, Schema: "public", Relation: "events", PlanRows: 100, PlanWidth: 16},
		}},
	}}
	return request
}

func benchmarkSharedCTE() InternalRequest {
	request := canonicalRequest()
	scan := func(path string) *pgexplain.PlanNode {
		return &pgexplain.PlanNode{Path: path, NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 10, PlanWidth: 32}
	}
	request.Plan.Root = &pgexplain.PlanNode{Path: "0", NodeType: "Append", Known: true, PlanRows: 20, PlanWidth: 32, Children: []*pgexplain.PlanNode{
		{Path: "0.0", NodeType: "Materialize", Known: true, PlanRows: 10, PlanWidth: 32, Children: []*pgexplain.PlanNode{scan("0.0.0")}},
		{Path: "0.1", NodeType: "Materialize", Known: true, PlanRows: 10, PlanWidth: 32, Children: []*pgexplain.PlanNode{scan("0.1.0")}},
	}}
	return request
}

func benchmarkWindowOrdering() InternalRequest {
	request := canonicalRequest()
	request.Plan.Root = &pgexplain.PlanNode{Path: "0", NodeType: "WindowAgg", Known: true, PlanRows: 10, PlanWidth: 40, Children: []*pgexplain.PlanNode{{
		Path: "0.0", NodeType: "Sort", Known: true, PlanRows: 10, PlanWidth: 32,
		SortKeys: []pgexplain.SortKey{{Expression: "tenant_id"}, {Expression: "payload"}},
		Children: []*pgexplain.PlanNode{{Path: "0.0.0", NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 10, PlanWidth: 32}},
	}}}
	return request
}

func benchmarkMaximumCandidates() InternalRequest {
	request := canonicalRequest()
	base := request.Candidates[0].Candidates[0]
	request.Candidates[0].Candidates = make([]pgoptimizer.IndexCandidate, 0, absoluteMaxCandidates)
	for i := 0; i < absoluteMaxCandidates; i++ {
		candidate := base
		candidate.Design.Name = fmt.Sprintf("idx_items_tenant_id_%02d", i)
		ddl, _ := pgoptimizer.RenderCreateIndex(candidate.Design)
		candidate.Suggestion = &analysis.Suggestion{ID: "PG.INDEX." + candidate.Design.Name, Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl}}
		request.Candidates[0].Candidates = append(request.Candidates[0].Candidates, candidate)
	}
	request.MaxCandidates = absoluteMaxCandidates
	return request
}

func benchmarkRelation(oid uint32, name string) *pgdb.Relation {
	return &pgdb.Relation{
		OID: oid, Schema: "public", Name: name, Pages: 100, Tuples: 10000,
		Columns:    []pgdb.Column{{Name: "id", TypeName: "int8"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "id", NDistinct: -1, AverageWidth: 8}},
	}
}
