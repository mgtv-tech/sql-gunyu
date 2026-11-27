package postgresql

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestSpecialIndexAgentRequestLanguageAndOfflineBoundary(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, sql := range []string{`SELECT id FROM events WHERE lower(label) = 'abc'`, `SELECT id FROM events WHERE id=1 AND label IS NULL`, `SELECT id FROM events WHERE label ILIKE '%abc%'`} {
		statement, err := parser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Kind: "r", Tuples: 1000, Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 23, TypeName: "int4"}, {AttributeNumber: 2, Name: "label", TypeOID: 25, TypeName: "text", Nullable: true, CollationOID: 100}}, Statistics: []pgdb.ColumnStatistics{{Column: "label", NullFraction: .1, AverageWidth: 32}}}
		evidence := &pgdb.SpecialIndexCapabilities{LowerImmutable: true, LowerVisible: true, DeterministicCollations: []uint32{100}, TrigramOpclasses: []pgdb.TrigramOpclass{{Schema: "public", Name: "gin_trgm_ops", Method: "gin"}}}
		for _, lang := range []string{"", "en", "zh-CN"} {
			opts := []analysis.RequestOption{analysis.WithLanguage(lang)}
			// Same registry/catalog/request language wiring as connected Analyze;
			// deliberately no server behavior or live EXPLAIN claim in this unit test.
			issues := optimizer.NewDefaultRegistry().Analyze(&optimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, SpecialIndexes: evidence, Plan: &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "events", PlanRows: 1000}}, Catalog: agent.catalog, Language: agent.resolveLanguage(opts...)})
			count := 0
			for _, i := range issues {
				if i.Rule == "PG.EXPRESSION_INDEX_CANDIDATE" || i.Rule == "PG.PARTIAL_INDEX_CANDIDATE" || i.Rule == "PG.TRGM_LIKE_CANDIDATE" {
					count++
					if i.Suggestions[0].Action == nil || strings.Contains(i.Description.Text, "索引") != (lang != "en") {
						t.Fatalf("request %q: %+v", lang, i)
					}
				}
			}
			if count != 1 {
				t.Fatalf("candidate count=%d", count)
			}
			result, err := agent.AnalyzeStatic(ctx, sql, opts...)
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range result.Issues {
				for _, s := range i.Suggestions {
					if s.Action != nil && strings.HasPrefix(s.Action.SQL, "CREATE INDEX") {
						t.Fatal("offline emitted catalog-backed action")
					}
				}
			}
		}
	}
}

func TestHashAggregateAgentRequestLanguage(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	raw := []byte(`[{"Plan":{"Node Type":"Aggregate","Strategy":"Hashed","Plan Rows":100,"Plan Width":32,"Plans":[{"Node Type":"Seq Scan","Plan Rows":10000}]}}]`)
	for _, version := range []string{"16.14", "17.10"} {
		for _, lang := range []string{"", "en", "zh-CN"} {
			result, err := agent.AnalyzeRuntimePlan(ctx, raw, version, analysis.WithLanguage(lang))
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, i := range result.Issues {
				if i.Rule == "PG.LARGE_AGGREGATION" {
					count++
					if i.Severity != analysis.SeverityInfo || strings.Contains(i.Description.Text, "聚合") != (lang != "en") {
						t.Fatalf("%s: %+v", lang, i)
					}
				}
			}
			if count != 1 || len(result.Assessment.Evaluations) != 0 {
				t.Fatalf("result=%+v", result)
			}
		}
	}
}
