package optimizer

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func whereIndexContext(t testing.TB, sql string, indexes ...pgdb.Index) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	relation := catalogTestContext().Relations[0]
	relation.Indexes = indexes
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: relation.OID, Schema: relation.Schema, Name: relation.Name}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Language: "en"}
}

func whereIndexIssues(ctx *AnalyzeContext) []*analysis.Issue {
	var result []*analysis.Issue
	for _, issue := range NewDefaultRegistry().Analyze(ctx) {
		switch issue.Rule {
		case "PG.PREDICATE_EXPRESSION", "PG.WHERE_COLUMN_WITHOUT_INDEX", "PG.COMPOSITE_INDEX_LEADING_COLUMN":
			result = append(result, issue)
		}
	}
	return result
}

func TestWhereIndexMissingAndLeadingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, sql, rule string
		indexes         []pgdb.Index
	}{
		{"no index", `SELECT id FROM events WHERE id = 7`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"range reversed", `SELECT id FROM events WHERE 7 < id`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"in", `SELECT id FROM events WHERE id IN (7, 8)`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"between", `SELECT id FROM events WHERE id BETWEEN 7 AND 8`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"null test", `SELECT id FROM events WHERE id IS NULL`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"update", `UPDATE events SET label = 'a' WHERE id = 7`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"delete", `DELETE FROM events WHERE id = 7`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{"projection excluded", `SELECT id = 7 FROM events`, "", nil},
		{"having excluded", `SELECT id FROM events GROUP BY id HAVING id = 7`, "", nil},
		{"function argument excluded", `SELECT id FROM events WHERE coalesce(id = 7, true)`, "", nil},
		{"null comparison excluded", `SELECT id FROM events WHERE id = NULL`, "", nil},
		{"prefix", `SELECT id FROM events WHERE id = 7`, "", []pgdb.Index{catalogTestIndex("btree", "id", "label")}},
		{"nonprefix", `SELECT id FROM events WHERE id = 7`, "PG.COMPOSITE_INDEX_LEADING_COLUMN", []pgdb.Index{catalogTestIndex("btree", "label", "id")}},
		{"leading filter", `SELECT id FROM events WHERE label = 'x' AND id = 7`, "", []pgdb.Index{catalogTestIndex("btree", "label", "id")}},
		{"leading join", `SELECT a.id FROM events a JOIN events b ON a.label = b.label WHERE a.id = 7`, "", []pgdb.Index{catalogTestIndex("btree", "label", "id")}},
		{"other alias cannot supply prefix", `SELECT a.id FROM events a JOIN events b ON b.label = 'x' WHERE a.id = 7`, "PG.COMPOSITE_INDEX_LEADING_COLUMN", []pgdb.Index{catalogTestIndex("btree", "label", "id")}},
		{"ambiguous column", `SELECT a.id FROM events a, events b WHERE id = 7`, "", nil},
		{"alternative hash", `SELECT id FROM events WHERE id = 7`, "", []pgdb.Index{catalogTestIndex("hash", "id")}},
		{"alternative prefix", `SELECT id FROM events WHERE id = 7`, "", []pgdb.Index{catalogTestIndex("btree", "label", "id"), catalogTestIndex("btree", "id")}},
		{"nested scope conservative", `SELECT id FROM events WHERE id IN (SELECT id FROM events)`, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := whereIndexContext(t, tc.sql, tc.indexes...)
			issues := whereIndexIssues(ctx)
			if tc.rule == "" {
				if len(issues) != 0 {
					t.Fatalf("unexpected: %+v", issues[0])
				}
				return
			}
			if len(issues) != 1 {
				t.Fatalf("issues=%+v conditions=%+v", issues, ctx.Statement.Conditions)
			}
			issue := issues[0]
			if issue.Rule != tc.rule || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Source != analysis.IssueSourceCombined || issue.Severity != analysis.SeverityInfo || issue.Category != "PERFORMANCE" || issue.Clause != "WHERE" || issue.Schema != "public" || issue.Table != "events" || issue.Column != "id" || issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset || issue.Description.Text == "" || len(issue.Suggestions) != 0 {
				t.Fatalf("fields=%+v", issue)
			}
		})
	}
}

func TestWhereIndexCatalogUncertaintyAndPlanSuppression(t *testing.T) {
	for _, composite := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			mutate func(*AnalyzeContext)
			want   bool
		}{
			{"baseline", func(*AnalyzeContext) {}, true},
			{"no bound", func(c *AnalyzeContext) { c.Bound = nil }, false},
			{"no catalog", func(c *AnalyzeContext) { c.Relations = nil }, false},
			{"wrong OID", func(c *AnalyzeContext) { c.Bound.Relations[0].OID = 99 }, false},
			{"expression uncertainty", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "")
				idx.Expression = "abs(id)"
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, false},
			{"partial potential prefix", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "id")
				idx.Predicate = "id > 0"
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, false},
			{"include is not search key", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "label")
				idx.IncludeColumns = []string{"id"}
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, true},
			{"invalid is not coverage", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "id")
				idx.Valid = false
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, true},
			{"not ready is not coverage", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "id")
				idx.Ready = false
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, true},
			{"not live is not coverage", func(c *AnalyzeContext) {
				idx := catalogTestIndex("btree", "id")
				idx.Live = false
				c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
			}, true},
			{"native index path", func(c *AnalyzeContext) {
				c.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Index Scan", Relation: "events", Schema: "public", Alias: "events"}}
			}, false},
			{"bitmap path", func(c *AnalyzeContext) {
				c.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Bitmap Heap Scan", Relation: "events", Schema: "public", Alias: "events"}}
			}, false},
			{"other native schema", func(c *AnalyzeContext) {
				c.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Index Scan", Relation: "events", Schema: "archive"}}
			}, true},
		} {
			t.Run(tc.name+map[bool]string{true: "/composite", false: "/missing"}[composite], func(t *testing.T) {
				ctx := whereIndexContext(t, `SELECT id FROM events WHERE id = 7`)
				if composite {
					ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "label", "id")}
				}
				tc.mutate(ctx)
				got := whereIndexIssues(ctx)
				if (len(got) == 1) != tc.want {
					t.Fatalf("issues=%+v want=%v", got, tc.want)
				}
			})
		}
	}
}

func TestPredicateExpressionEnrichesExistingIssue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*AnalyzeContext)
		combined bool
	}{
		{"plain btree", func(*AnalyzeContext) {}, true},
		{"no index", func(c *AnalyzeContext) { c.Relations[0].Indexes = nil }, false},
		{"invalid", func(c *AnalyzeContext) { c.Relations[0].Indexes[0].Valid = false }, false},
		{"partial", func(c *AnalyzeContext) { c.Relations[0].Indexes[0].Predicate = "id > 0" }, false},
		{"hash", func(c *AnalyzeContext) { c.Relations[0].Indexes[0].AccessMethod = "hash" }, false},
		{"include only", func(c *AnalyzeContext) {
			c.Relations[0].Indexes[0].KeyColumns = []string{"label"}
			c.Relations[0].Indexes[0].IncludeColumns = []string{"id"}
		}, false},
		{"expression alternative", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "")
			idx.Expression = "abs(id)"
			c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
		}, false},
		{"unknown opclass", func(c *AnalyzeContext) { c.Relations[0].Indexes[0].OperatorClasses = []string{"custom_ops"} }, false},
		{"offline", func(c *AnalyzeContext) { c.Bound = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id) = 7`, catalogTestIndex("btree", "id"))
			tc.mutate(ctx)
			issues := whereIndexIssues(ctx)
			if len(issues) != 1 {
				t.Fatalf("issues=%+v", issues)
			}
			issue := issues[0]
			if issue.Rule != "PG.PREDICATE_EXPRESSION" || (issue.Source == analysis.IssueSourceCombined) != tc.combined || issue.Column != "id" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
				t.Fatalf("issue=%+v", issue)
			}
			if tc.combined && !strings.Contains(issue.Description.Text, "existing ordinary B-tree") {
				t.Fatalf("description=%q", issue.Description.Text)
			}
		})
	}
}

func TestWhereIndexStableLocalizedAndConcurrent(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`SELECT id FROM events WHERE id = 7`, `SELECT id FROM events WHERE abs(id) = 7`} {
		for _, indexes := range [][]pgdb.Index{nil, {catalogTestIndex("btree", "label", "id")}} {
			ctx := whereIndexContext(t, sql, indexes...)
			ctx.Catalog = catalog
			english := whereIndexIssues(ctx)
			ctx.Language = "zh-CN"
			chinese := whereIndexIssues(ctx)
			if len(english) != 1 || len(chinese) != 1 {
				t.Fatalf("localization issue counts: %d %d", len(english), len(chinese))
			}
			wantChinese := "索引"
			if chinese[0].Source == analysis.IssueSourceAST {
				wantChinese = "谓词对包含列"
			}
			if english[0].Description.Text == chinese[0].Description.Text || !strings.Contains(chinese[0].Description.Text, wantChinese) || strings.Contains(chinese[0].Description.Text, "{{") {
				t.Fatalf("localization: %q %q", english[0].Description.Text, chinese[0].Description.Text)
			}
			before, _ := json.Marshal(ctx.Relations)
			var wg sync.WaitGroup
			for n := 0; n < 8; n++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; i < 10; i++ {
						if got := whereIndexIssues(ctx); !reflect.DeepEqual(got, chinese) {
							t.Error("unstable issues")
						}
					}
				}()
			}
			wg.Wait()
			after, _ := json.Marshal(ctx.Relations)
			if string(before) != string(after) {
				t.Fatal("mutated catalog")
			}
		}
	}
}

func TestWhereIndexOrderDedupAndLiteralIndependence(t *testing.T) {
	var baseline []byte
	for _, sql := range []string{
		`SELECT id FROM events WHERE id = 7 OR id = 8`,
		`SELECT id FROM events WHERE id = 1 OR id = 2`,
	} {
		for _, reverse := range []bool{false, true} {
			indexes := []pgdb.Index{catalogTestIndex("btree", "label", "id"), catalogTestIndex("btree", "payload", "id")}
			if reverse {
				indexes[0], indexes[1] = indexes[1], indexes[0]
			}
			issues := whereIndexIssues(whereIndexContext(t, sql, indexes...))
			if len(issues) != 1 || issues[0].Rule != "PG.COMPOSITE_INDEX_LEADING_COLUMN" || !strings.Contains(issues[0].Description.Text, `"label", "payload"`) {
				t.Fatalf("dedup/leading columns: %+v", issues)
			}
			encoded, err := json.Marshal(issues)
			if err != nil {
				t.Fatal(err)
			}
			if baseline == nil {
				baseline = encoded
			} else if string(encoded) != string(baseline) {
				t.Fatalf("index order or predicate literal changed diagnostic: %s != %s", encoded, baseline)
			}
		}
	}
}

func TestWhereIndexQuotedCatalogIdentity(t *testing.T) {
	for _, column := range []string{`"ID"`, `id`} {
		statement, err := parser.Parse(`SELECT 1 FROM "Audit"."Events" AS "E" WHERE "E".` + column + ` = 7`)
		if err != nil {
			t.Fatal(err)
		}
		relation := &pgdb.Relation{OID: 10, Schema: "Audit", Name: "Events", Columns: []pgdb.Column{{AttributeNumber: 1, Name: "ID", TypeName: "int4"}}}
		bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: relation.OID, Schema: relation.Schema, Name: relation.Name}}, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		issues := whereIndexIssues(&AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Language: "en"})
		if column == `id` {
			if len(issues) != 0 {
				t.Fatal("unquoted id incorrectly matched quoted ID")
			}
		} else if len(issues) != 1 || issues[0].Schema != "Audit" || issues[0].Table != "Events" || issues[0].Column != "ID" || issues[0].Rule != "PG.WHERE_COLUMN_WITHOUT_INDEX" {
			t.Fatalf("quoted identity: %+v", issues)
		}
	}
}

func TestCompositeIndexRequiresOrdinaryLiveBTree(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*pgdb.Index)
	}{
		{"invalid", func(i *pgdb.Index) { i.Valid = false }},
		{"not ready", func(i *pgdb.Index) { i.Ready = false }},
		{"not live", func(i *pgdb.Index) { i.Live = false }},
		{"partial", func(i *pgdb.Index) { i.Predicate = "id > 0" }},
		{"expression", func(i *pgdb.Index) { i.Expression = "lower(label)" }},
		{"unknown operator class", func(i *pgdb.Index) { i.OperatorClasses = []string{"custom_ops", "int4_ops"} }},
		{"different collation", func(i *pgdb.Index) { i.Collations = []string{"other_collation", ""} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := catalogTestIndex("btree", "label", "id")
			tc.mutate(&index)
			ctx := whereIndexContext(t, `SELECT id FROM events WHERE id = 7`, index)
			if issues := (compositeIndexLeadingColumnRule{}).Analyze(ctx); len(issues) != 0 {
				t.Fatalf("non-ordinary index used as positive evidence: %+v", issues)
			}
		})
	}
}

func BenchmarkWhereIndexCatalog(b *testing.B) {
	ctx := whereIndexContext(b, `SELECT id FROM events WHERE id = 7`, catalogTestIndex("btree", "label", "id"))
	registry := NewDefaultRegistry()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		registry.Analyze(ctx)
	}
}
