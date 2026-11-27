package optimizer

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestSpecialIndexRegistration(t *testing.T) {
	expected := map[string]Requirement{
		"PG.EXPRESSION_INDEX_CANDIDATE": RequiresBoth,
		"PG.PARTIAL_INDEX_CANDIDATE":    RequiresBoth,
		"PG.TRGM_LIKE_CANDIDATE":        RequiresBoth,
	}
	registry := NewDefaultRegistry()
	if len(registry.rules) != 144 {
		t.Fatalf("registered rules=%d", len(registry.rules))
	}
	for _, rule := range registry.rules {
		if requirement, ok := expected[rule.Name()]; ok {
			if rule.Requirements() != requirement {
				t.Fatalf("%s evidence=%v", rule.Name(), rule.Requirements())
			}
			delete(expected, rule.Name())
		}
	}
	if len(expected) != 0 {
		t.Fatalf("unregistered special rules=%v", expected)
	}
}

func specialIndexContext(t *testing.T, sql string) *AnalyzeContext {
	t.Helper()
	c := whereIndexContext(t, sql)
	c.Relations[0].Kind = "r"
	c.Relations[0].Columns[2].Nullable = true
	c.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "events", PlanRows: 1000}}
	c.Relations[0].Statistics[0].NullFraction = 0.1
	c.SpecialIndexes = &pgdb.SpecialIndexCapabilities{LowerImmutable: true, LowerVisible: true, DeterministicCollations: []uint32{100}, TrigramOpclasses: []pgdb.TrigramOpclass{{Schema: "extensions", Name: "gin_trgm_ops", Method: "gin"}, {Schema: "extensions", Name: "gist_trgm_ops", Method: "gist"}}}
	return c
}

func specialIndexIssues(c *AnalyzeContext) []*analysis.Issue {
	var result []*analysis.Issue
	for _, i := range NewDefaultRegistry().Analyze(c) {
		if strings.HasSuffix(i.Rule, "_INDEX_CANDIDATE") || i.Rule == "PG.TRGM_LIKE_CANDIDATE" {
			result = append(result, i)
		}
	}
	return result
}

func TestSpecialIndexCandidates(t *testing.T) {
	for _, tc := range []struct {
		sql, rule, ddl string
		actions        int
	}{
		{`SELECT id FROM events WHERE lower(label) = 'abc'`, "PG.EXPRESSION_INDEX_CANDIDATE", `pg_catalog.lower("label")`, 1},
		{`SELECT id FROM events ORDER BY pg_catalog.lower(label) DESC`, "PG.EXPRESSION_INDEX_CANDIDATE", `pg_catalog.lower("label")`, 1},
		{`SELECT id FROM events WHERE id = 1 AND label IS NULL`, "PG.PARTIAL_INDEX_CANDIDATE", `WHERE "label" IS NULL`, 1},
		{`SELECT id FROM events WHERE label ILIKE '%abc%'`, "PG.TRGM_LIKE_CANDIDATE", `"extensions"."gin_trgm_ops"`, 2},
	} {
		t.Run(tc.rule+tc.sql, func(t *testing.T) {
			c := specialIndexContext(t, tc.sql)
			issues := specialIndexIssues(c)
			if len(issues) != 1 {
				t.Fatalf("issues=%+v", issues)
			}
			i := issues[0]
			if i.Rule != tc.rule || i.Source != analysis.IssueSourceCombined || i.Severity != analysis.SeverityInfo || i.Schema != "public" || i.Table != "events" || i.Location == nil {
				t.Fatalf("issue=%+v", i)
			}
			if len(i.Suggestions) != tc.actions {
				t.Fatalf("suggestions=%+v", i.Suggestions)
			}
			for n, s := range i.Suggestions {
				if s.Summary != i.Description.Text || s.SummaryRef == nil || s.SummaryRef.ID != i.Description.Ref.ID {
					t.Fatal("special-index summary lost its structured description reference")
				}
				if s.Action == nil || s.Action.SQL == "" || s.Reason == "" || s.Type != analysis.SuggestionIndex {
					t.Fatalf("suggestion=%+v", s)
				}
				if n == 0 && !strings.Contains(s.Action.SQL, tc.ddl) {
					t.Fatalf("DDL=%s", s.Action.SQL)
				}
				tree, err := pgquery.Parse(s.Action.SQL)
				if err != nil {
					t.Fatalf("DDL syntax: %v", err)
				}
				index := tree.GetStmts()[0].GetStmt().GetIndexStmt()
				if index == nil || index.GetRelation().GetSchemaname() != "public" || index.GetRelation().GetRelname() != "events" || len(index.GetIndexParams()) != 1 || index.GetUnique() {
					t.Fatalf("index AST=%+v", index)
				}
				if (index.GetWhereClause() != nil) != (tc.rule == "PG.PARTIAL_INDEX_CANDIDATE") {
					t.Fatalf("predicate AST=%+v", index)
				}
			}
		})
	}
}

func TestSpecialIndexSafetyBoundaries(t *testing.T) {
	expression := `SELECT id FROM events WHERE lower(label) = 'abc'`
	partial := `SELECT id FROM events WHERE id = 1 AND label IS NULL`
	trgm := `SELECT id FROM events WHERE label LIKE '%abc%'`
	for _, tc := range []struct {
		name, sql       string
		mutate          func(*AnalyzeContext)
		issues, actions int
	}{
		{"expression missing proof", expression, func(c *AnalyzeContext) { c.SpecialIndexes = nil }, 1, 0},
		{"expression volatile", expression, func(c *AnalyzeContext) { c.SpecialIndexes.LowerImmutable = false }, 1, 0},
		{"expression shadowed", expression, func(c *AnalyzeContext) { c.SpecialIndexes.LowerVisible = false }, 1, 0},
		{"expression qualified ignores shadow", `SELECT id FROM events WHERE pg_catalog.lower(label) = 'abc'`, func(c *AnalyzeContext) { c.SpecialIndexes.LowerVisible = false }, 1, 1},
		{"expression custom namespace", `SELECT id FROM events WHERE custom.lower(label) = 'abc'`, func(*AnalyzeContext) {}, 0, 0},
		{"expression wrong overload", expression, func(c *AnalyzeContext) { c.Relations[0].Columns[2].TypeOID = 1043 }, 0, 0},
		{"expression unknown width", expression, func(c *AnalyzeContext) { c.Relations[0].Statistics = nil }, 1, 0},
		{"expression too wide", expression, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].AverageWidth = 2705 }, 1, 0},
		{"expression existing uncertain", expression, func(c *AnalyzeContext) {
			i := catalogTestIndex("btree", "")
			i.Expression = "lower(label)"
			c.Relations[0].Indexes = []pgdb.Index{i}
		}, 0, 0},
		{"expression index invalid", expression, func(c *AnalyzeContext) {
			i := catalogTestIndex("btree", "")
			i.Expression = "lower(label)"
			i.Valid = false
			c.Relations[0].Indexes = []pgdb.Index{i}
		}, 1, 1},
		{"partial no statistics", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics = nil }, 1, 0},
		{"partial stale statistics", partial, func(c *AnalyzeContext) {
			c.Relations[0].StatisticsMaintenance.ModificationsSinceAnalyze = 100
			c.Relations[0].StatisticsMaintenance.AnalyzeThreshold = 100
		}, 1, 0},
		{"partial high fraction", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].NullFraction = .31 }, 1, 0},
		{"partial boundary", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].NullFraction = .3 }, 1, 1},
		{"partial empty", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].NullFraction = 0 }, 1, 0},
		{"partial invalid statistics", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].NullFraction = math.NaN() }, 1, 0},
		{"partial inherited statistics", partial, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].Inherited = true }, 1, 0},
		{"partial not null", `SELECT id FROM events WHERE id = 1 AND label IS NOT NULL`, func(c *AnalyzeContext) { c.Relations[0].Statistics[0].NullFraction = .9 }, 1, 1},
		{"partial constant policy not inferred", `SELECT id FROM events WHERE id = 1 AND label = 'active'`, func(*AnalyzeContext) {}, 0, 0},
		{"partial OR", `SELECT id FROM events WHERE id = 1 OR label IS NULL`, func(*AnalyzeContext) {}, 0, 0},
		{"partial NOT", `SELECT id FROM events WHERE id = 1 AND NOT (label IS NULL)`, func(*AnalyzeContext) {}, 0, 0},
		{"partial self join key isolation", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.label IS NULL AND b.id = 1`, func(c *AnalyzeContext) { c.Plan.Root.Alias = "a" }, 0, 0},
		{"partial existing key", partial, func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "id")} }, 0, 0},
		{"trgm missing extension", trgm, func(c *AnalyzeContext) { c.SpecialIndexes.TrigramOpclasses = nil }, 1, 0},
		{"trgm unknown collation", trgm, func(c *AnalyzeContext) { c.SpecialIndexes.DeterministicCollations = nil }, 1, 0},
		{"trgm incompatible opclass", trgm, func(c *AnalyzeContext) {
			c.SpecialIndexes.TrigramOpclasses[0].Name = "other_ops"
			c.SpecialIndexes.TrigramOpclasses = c.SpecialIndexes.TrigramOpclasses[:1]
		}, 1, 0},
		{"trgm short pattern", `SELECT id FROM events WHERE label LIKE '%ab%'`, func(*AnalyzeContext) {}, 0, 0},
		{"trgm prefix pattern", `SELECT id FROM events WHERE label LIKE 'abc%'`, func(*AnalyzeContext) {}, 0, 0},
		{"trgm negative pattern", `SELECT id FROM events WHERE label NOT LIKE '%abc%'`, func(*AnalyzeContext) {}, 0, 0},
		{"trgm existing gist", trgm, func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("gist", "label")} }, 0, 0},
		{"no plan", expression, func(c *AnalyzeContext) { c.Plan = nil }, 0, 0},
		{"wrong alias", expression, func(c *AnalyzeContext) { c.Plan.Root.Alias = "other" }, 0, 0},
		{"small table", expression, func(c *AnalyzeContext) { c.Relations[0].Tuples = 999 }, 0, 0},
		{"already index scan", expression, func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Index Scan" }, 0, 0},
		{"partitioned relation", expression, func(c *AnalyzeContext) { c.Relations[0].Kind = "p" }, 0, 0},
		{"nested block excluded", `SELECT id FROM events WHERE lower(label) IN (SELECT label FROM events)`, func(*AnalyzeContext) {}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := specialIndexContext(t, tc.sql)
			tc.mutate(c)
			issues := specialIndexIssues(c)
			actions := 0
			for _, i := range issues {
				for _, s := range i.Suggestions {
					if s.Action != nil {
						actions++
					} else if s.Reason == "" {
						t.Fatal("missing unsafe reason")
					}
				}
			}
			if len(issues) != tc.issues || actions != tc.actions {
				t.Fatalf("issues=%d actions=%d want %d/%d: %+v", len(issues), actions, tc.issues, tc.actions, issues)
			}
		})
	}
}

func TestSpecialIndexExpressionJoinAndProofDedup(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		visible bool
		actions int
	}{
		{`SELECT a.id FROM events a JOIN events b ON lower(a.label) = lower(b.label)`, true, 1},
		{`SELECT a.id FROM events a JOIN events b ON lower(a.label) = lower(b.id)`, true, 0},
		{`SELECT a.id FROM events a JOIN events b ON pg_catalog.lower(a.label) = custom.lower(b.label)`, true, 0},
		{`SELECT a.id FROM events a JOIN events b ON pg_catalog.lower(a.label) = lower(b.label)`, false, 0},
		{`SELECT a.id FROM events a WHERE lower(a.label) = 'a' AND pg_catalog.lower(a.label) = 'b'`, false, 1},
		{`SELECT a.id FROM events a WHERE pg_catalog.lower(a.label) = 'b' AND lower(a.label) = 'a'`, false, 1},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			c := specialIndexContext(t, tc.sql)
			c.Plan.Root.Alias = "a"
			c.SpecialIndexes.LowerVisible = tc.visible
			issues := specialIndexIssues(c)
			if len(issues) != 1 {
				t.Fatalf("issues=%+v", issues)
			}
			actions := 0
			for _, s := range issues[0].Suggestions {
				if s.Action != nil {
					actions++
				}
			}
			if actions != tc.actions {
				t.Fatalf("actions=%d want=%d", actions, tc.actions)
			}
		})
	}
}

func TestSpecialIndexDeterminismAndLiteralIndependence(t *testing.T) {
	for _, pair := range [][2]string{
		{`SELECT id FROM events WHERE lower(label) = 'a'`, `SELECT id FROM events WHERE lower(label) = 'longer text'`},
		{`SELECT id FROM events WHERE id = 1 AND label IS NULL`, `SELECT id FROM events WHERE label IS NULL AND id = 200`},
		{`SELECT id FROM events WHERE label LIKE '%abc%'`, `SELECT id FROM events WHERE label ILIKE '%different%'`},
	} {
		var want []string
		for _, sql := range pair {
			c := specialIndexContext(t, sql)
			before, _ := json.Marshal(c.Relations)
			for n := 0; n < 3; n++ {
				var got []string
				for _, i := range specialIndexIssues(c) {
					for _, s := range i.Suggestions {
						got = append(got, s.ID+"/"+s.Action.SQL)
					}
				}
				if want == nil {
					want = got
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatalf("unstable design: %v != %v", got, want)
				}
				c.SpecialIndexes.TrigramOpclasses[0], c.SpecialIndexes.TrigramOpclasses[1] = c.SpecialIndexes.TrigramOpclasses[1], c.SpecialIndexes.TrigramOpclasses[0]
			}
			after, _ := json.Marshal(c.Relations)
			if string(before) != string(after) {
				t.Fatal("mutated relation snapshot")
			}
		}
	}
}

func TestSpecialIndexLanguagesAndCatalogQueryGate(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`SELECT id FROM events WHERE lower(label) = 'abc'`, `SELECT id FROM events WHERE id = 1 AND label IS NULL`, `SELECT id FROM events WHERE label LIKE '%abc%'`} {
		c := specialIndexContext(t, sql)
		c.Catalog = catalog
		for _, lang := range []string{"en", "zh-CN"} {
			c.Language = lang
			for _, i := range specialIndexIssues(c) {
				if strings.Contains(i.Description.Text, "索引") != (lang == "zh-CN") {
					t.Fatalf("language=%s: %s", lang, i.Description.Text)
				}
				if strings.Contains(i.Suggestions[0].Reason, "工作负载") != (lang == "zh-CN") {
					t.Fatal("reason language")
				}
			}
		}
		wantsQuery := !strings.Contains(sql, "IS NULL")
		if NeedsSpecialIndexCapabilities(c.Statement) != wantsQuery {
			t.Fatalf("query gate: %s", sql)
		}
	}
	for _, sql := range []string{`SELECT id FROM events WHERE id=1`, `SELECT id FROM events WHERE label LIKE '%ab%'`, `SELECT id FROM events WHERE custom.lower(label) = 'abc'`} {
		s, err := parser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		if NeedsSpecialIndexCapabilities(s) {
			t.Fatalf("unexpected extra catalog query: %s", sql)
		}
	}
}

func TestSpecialIndexRendererQuotesIdentifiers(t *testing.T) {
	for _, kind := range []string{"expression", "partial", "trgm"} {
		d := specialIndexDesign{Schema: `s"x`, Table: `t"; DROP TABLE x;--`, Column: `c"x`, Kind: kind, NullOperator: "IS NULL", Keys: []string{`k"x`}, Opclass: pgdb.TrigramOpclass{Schema: `e"x`, Name: "gin_trgm_ops", Method: "gin"}}
		name, sql := d.render()
		tree, err := pgquery.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		if len(tree.GetStmts()) != 1 {
			t.Fatal("identifier injection")
		}
		index := tree.GetStmts()[0].GetStmt().GetIndexStmt()
		if index.GetIdxname() != name || index.GetRelation().GetRelname() != d.Table || index.GetRelation().GetSchemaname() != d.Schema {
			t.Fatalf("wrong identifiers: %+v", index)
		}
	}
}
