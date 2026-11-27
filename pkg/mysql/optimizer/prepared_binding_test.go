package optimizer

import (
	"context"
	"fmt"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestPreparedAnalysisPreservesSpellingAndRebindsServerModes(t *testing.T) {
	for _, mode := range []int{0, 1, 2} {
		for _, sql := range []string{
			"SELECT a.id FROM Orders a WHERE a.id = NULL OR a.id + 1 = 2",
			"SELECT A.id FROM Orders A JOIN orders b ON A.id=b.id WHERE A.id = NULL",
			"WITH Recent AS (SELECT id FROM Orders WHERE id = NULL) SELECT id FROM Recent",
			"SELECT a.id FROM Demo.Orders a JOIN Other.orders b ON a.id=b.id WHERE a.id = NULL",
		} {
			t.Run(fmt.Sprintf("%d/%s", mode, sql), func(t *testing.T) {
				p, err := NewOptimizer().PrepareAnalysis(context.Background(), sql, "en", WithAnalyzeDefaultDatabase("Demo"), WithAnalyzeCanonicalizer(relation.MustCanonicalizer(0)), WithAnalyzeUnprobedServer())
				if err != nil {
					t.Fatal(err)
				}
				stmt := p.stmt
				completed := len(p.completedChecks)
				if p.completedChecks["join_static.cross_schema"] {
					t.Fatal("unknown server completed semantic check")
				}
				for _, ref := range p.facts.TablesAnalyzed {
					if ref.Table != "Orders" && ref.Table != "orders" {
						t.Fatalf("physical spelling lost: %+v", ref)
					}
				}
				c := relation.MustCanonicalizer(mode)
				if err := p.BindCanonicalizer(c); err != nil {
					t.Fatal(err)
				}
				if p.stmt != stmt || len(p.completedChecks) != completed {
					t.Fatal("binding repeated parsing or checks")
				}
				for _, r := range p.results {
					if r == nil {
						continue
					}
					for _, f := range r.conditionFacts {
						if f.RelationKey != c.Key(f.RelationKey.Database, f.RelationKey.Table) {
							t.Fatal("condition fact retained stale keys")
						}
					}
				}
				p.continued = true
				if p.BindCanonicalizer(c) == nil {
					t.Fatal("consumed continuation rebound")
				}
			})
		}
	}
}
