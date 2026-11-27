package optimizer

import (
	"reflect"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func notInCatalogContext(t *testing.T, query string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	identities := []parser.RelationMetadata{
		{OID: 10, NamespaceOID: 20, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 20, Schema: "public", Name: "owners"},
		{OID: 12, NamespaceOID: 21, Schema: "archive", Name: "owners"},
	}
	bound, err := parser.Bind(statement, identities, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := &AnalyzeContext{Statement: statement, Bound: bound}
	for _, id := range identities {
		ctx.Relations = append(ctx.Relations, &pgdb.Relation{OID: id.OID, NamespaceOID: id.NamespaceOID, Schema: id.Schema, Name: id.Name, Kind: "r",
			Columns: []pgdb.Column{
				{AttributeNumber: 1, Name: "id", TypeOID: 23, Nullable: false},
				{AttributeNumber: 2, Name: "other_id", TypeOID: 23, Nullable: false},
				{AttributeNumber: 3, Name: "nullable_id", TypeOID: 23, Nullable: true},
			}})
	}
	return ctx
}

func TestNotInSubqueryCatalogNullability(t *testing.T) {
	for _, tc := range []struct {
		name, predicate string
		want            bool
		column          string
	}{
		{"not null", "a.id NOT IN (SELECT o.id FROM public.owners o)", false, "id"},
		{"nullable", "a.id NOT IN (SELECT o.nullable_id FROM public.owners o)", true, "id"},
		{"correlated filter", "a.id NOT IN (SELECT o.id FROM public.owners o WHERE o.other_id = a.other_id)", false, "id"},
		{"correlated nullable", "a.id NOT IN (SELECT o.nullable_id FROM public.owners o WHERE o.other_id = a.other_id)", true, "id"},
		{"unqualified output", "a.id NOT IN (SELECT id FROM public.owners)", false, "id"},
		{"schema qualified output", "a.id NOT IN (SELECT public.owners.id FROM public.owners)", false, "id"},
		{"different schema", "a.id NOT IN (SELECT archive.owners.id FROM archive.owners)", false, "id"},
		{"catalog qualifier unproven", "a.id NOT IN (SELECT o.id FROM otherdb.public.owners o)", true, "id"},
		{"quoted aliases", `a.id NOT IN (SELECT "O"."id" FROM public.owners "O")`, false, "id"},
		{"scope shadow", "a.id NOT IN (SELECT a.nullable_id FROM public.owners a)", true, "id"},
		{"outer output unproven", "a.id NOT IN (SELECT a.id FROM public.owners o)", true, "id"},
		{"two columns non null", "(a.id, a.other_id) NOT IN (SELECT o.id, o.other_id FROM public.owners o)", false, ""},
		{"second column nullable", "(a.id, a.other_id) NOT IN (SELECT o.id, o.nullable_id FROM public.owners o)", true, ""},
		{"row expression unproven", "(a.id, a.other_id) NOT IN (SELECT o.id, NULLIF(o.other_id, 1) FROM public.owners o)", true, ""},
		{"row with unknown null semantics", "(a.id, a.other_id) NOT IN (SELECT o.id, NULL FROM public.owners o)", true, ""},
		{"union output unproven", "a.id NOT IN (SELECT id FROM public.owners UNION SELECT id FROM public.accounts)", true, "id"},
		{"union all unproven", "a.id NOT IN (SELECT id FROM public.owners UNION ALL SELECT id FROM public.accounts)", true, "id"},
		{"null extending left join", "a.id NOT IN (SELECT o.id FROM public.accounts x LEFT JOIN public.owners o ON x.id=o.id)", true, "id"},
		{"null extending right join", "a.id NOT IN (SELECT x.id FROM public.accounts x RIGHT JOIN public.owners o ON x.id=o.id)", true, "id"},
		{"full join", "a.id NOT IN (SELECT o.id FROM public.accounts x FULL JOIN public.owners o ON x.id=o.id)", true, "id"},
		{"inner join", "a.id NOT IN (SELECT o.id FROM public.accounts x JOIN public.owners o ON x.id=o.id)", false, "id"},
		{"ambiguous output", "a.id NOT IN (SELECT id FROM public.accounts x JOIN public.owners o ON x.id=o.id)", true, "id"},
		{"using merged output", "a.id NOT IN (SELECT id FROM public.accounts JOIN public.owners USING(id))", true, "id"},
		{"renamed relation column", "a.id NOT IN (SELECT o.id FROM public.owners o(nullable_id, id))", true, "id"},
		{"derived output", "a.id NOT IN (SELECT d.id FROM (SELECT id FROM public.owners) d)", true, "id"},
		{"cte output", "a.id NOT IN (WITH q AS (SELECT id FROM public.owners) SELECT id FROM q)", false, "id"},
		{"rollup injects null", "a.id NOT IN (SELECT id FROM public.owners GROUP BY ROLLUP(id))", true, "id"},
		{"function output", "a.id NOT IN (SELECT NULLIF(id, 1) FROM public.owners)", true, "id"},
		{"filter is not catalog proof", "a.id NOT IN (SELECT nullable_id FROM public.owners WHERE nullable_id IS NOT NULL)", true, "id"},
		{"empty output not inferred", "a.id NOT IN (SELECT nullable_id FROM public.owners WHERE false)", true, "id"},
		{"positive in", "a.id IN (SELECT nullable_id FROM public.owners)", false, "id"},
		{"not arbitrary any", "NOT (a.id > ANY (SELECT nullable_id FROM public.owners))", false, "id"},
		{"negated all is positive in", "NOT (a.id <> ALL (SELECT nullable_id FROM public.owners))", false, "id"},
		{"explicit not", "NOT (a.id IN (SELECT id FROM public.owners))", false, "id"},
		{"all equivalent", "a.id <> ALL (SELECT id FROM public.owners)", false, "id"},
		{"nullable all", "a.id <> ALL (SELECT nullable_id FROM public.owners)", true, "id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := notInCatalogContext(t, "SELECT a.id FROM public.accounts a WHERE "+tc.predicate)
			issues := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx)
			if !tc.want {
				if len(issues) != 0 {
					t.Fatalf("unexpected: %#v", issues)
				}
				return
			}
			if len(issues) != 1 {
				t.Fatalf("issues=%#v", issues)
			}
			issue := issues[0]
			// Preserve the existing source-only identity contract: qualified references
			// report their alias; a row operand has only the query-block relation.
			schema, table := "", "a"
			if tc.column == "" {
				schema, table = "public", "accounts"
			}
			if issue.Rule != "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Source != analysis.IssueSourceAST || issue.Category != "CORRECTNESS" || issue.Type != "NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Schema != schema || issue.Table != table || issue.Column != tc.column || issue.Location == nil {
				t.Fatalf("fields=%#v", issue)
			}
			if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
				t.Fatalf("unsafe action: %#v", issue)
			}
			if again := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx); !reflect.DeepEqual(issues, again) {
				t.Fatal("unstable result")
			}
		})
	}
}

func TestNotInSubqueryClausesAndSiblingScope(t *testing.T) {
	for _, tc := range []struct{ query, clause string }{
		{`SELECT a.id FROM public.accounts a GROUP BY a.id HAVING a.id NOT IN (SELECT nullable_id FROM public.owners)`, "HAVING"},
		{`SELECT a.id FROM public.accounts a JOIN public.owners x ON a.id NOT IN (SELECT nullable_id FROM public.owners)`, "JOIN_ON"},
		{`UPDATE public.accounts a SET other_id=1 WHERE a.id NOT IN (SELECT nullable_id FROM public.owners)`, "WHERE"},
		{`DELETE FROM public.accounts a WHERE a.id NOT IN (SELECT nullable_id FROM public.owners)`, "WHERE"},
		{`SELECT a.id FROM public.accounts a WHERE a.id NOT IN (SELECT id FROM public.owners) AND a.id NOT IN (SELECT nullable_id FROM public.owners)`, "WHERE"},
		{`SELECT a.id FROM public.accounts a WHERE a.id NOT IN (SELECT o.id FROM public.owners o WHERE o.id NOT IN (SELECT nullable_id FROM public.owners))`, "WHERE"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			ctx := notInCatalogContext(t, tc.query)
			issues := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx)
			if len(issues) != 1 || issues[0].Clause != tc.clause || issues[0].Suggestions[0].Action != nil {
				t.Fatalf("issues=%#v", issues)
			}
			// Changing only the proven physical column suppresses in every clause.
			ctx.Relations[1].Columns[2].Nullable = false
			if got := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx); len(got) != 0 {
				t.Fatalf("proof not applied=%#v", got)
			}
		})
	}
}

func TestNotInSubqueryConcurrentReadAndEvidenceCopy(t *testing.T) {
	ctx := notInCatalogContext(t, `SELECT a.id FROM public.accounts a WHERE a.id NOT IN (SELECT o.id FROM public.owners o)`)
	registry := NewRegistry(notInSubqueryNullSemanticsRule{})
	var wait sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for iteration := 0; iteration < 100; iteration++ {
				if got := registry.Analyze(ctx); len(got) != 0 {
					t.Error("shared proof changed")
					return
				}
				for _, condition := range ctx.Statement.Conditions {
					columns, ok := ctx.Statement.NotInSubqueryOutputColumns(condition)
					if ok {
						columns[0].Column.Value = "caller-owned copy"
					}
				}
			}
		}()
	}
	wait.Wait()
	// Relation order is not a proof input, and the shared snapshot was not mutated.
	ctx.Relations[0], ctx.Relations[2] = ctx.Relations[2], ctx.Relations[0]
	if got := registry.Analyze(ctx); len(got) != 0 || ctx.Relations[1].Columns[0].Name != "id" {
		t.Fatal("catalog mutation or order-dependent proof")
	}
}

func TestNotInSubqueryMissingEvidenceRetainsDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*AnalyzeContext)
	}{
		{"offline", func(c *AnalyzeContext) { c.Bound = nil; c.Relations = nil }},
		{"missing catalog", func(c *AnalyzeContext) { c.Relations = nil }},
		{"missing columns", func(c *AnalyzeContext) { c.Relations[1].Columns = nil }},
		{"nullable", func(c *AnalyzeContext) { c.Relations[1].Columns[0].Nullable = true }},
		{"zero null fraction not proof", func(c *AnalyzeContext) {
			c.Relations[1].Columns[0].Nullable = true
			c.Relations[1].Statistics = []pgdb.ColumnStatistics{{Column: "id", NullFraction: 0}}
		}},
		{"wrong identity", func(c *AnalyzeContext) { c.Relations[1].OID = 90 }},
		{"wrong schema", func(c *AnalyzeContext) { c.Relations[1].Schema = "archive" }},
		{"wrong namespace", func(c *AnalyzeContext) { c.Relations[1].NamespaceOID = 21 }},
		{"duplicate identity", func(c *AnalyzeContext) { c.Relations = append(c.Relations, c.Relations[1]) }},
		{"foreign relation", func(c *AnalyzeContext) { c.Relations[1].Kind = "f" }},
		{"invalid attribute", func(c *AnalyzeContext) { c.Relations[1].Columns[0].AttributeNumber = 0 }},
		{"mismatched bound statement", func(c *AnalyzeContext) { c.Bound.Statement = &parser.Statement{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := notInCatalogContext(t, "SELECT a.id FROM public.accounts a WHERE a.id NOT IN (SELECT o.id FROM public.owners o)")
			tc.mutate(ctx)
			issues := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx)
			if len(issues) != 1 || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Action != nil {
				t.Fatalf("unsafe suppression/action: %#v", issues)
			}
		})
	}
}
