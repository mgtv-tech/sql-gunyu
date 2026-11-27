package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func queryExpressionTestContext(t *testing.T, sql string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	identities := []parser.RelationMetadata{
		{OID: 10, NamespaceOID: 20, Schema: "public", Name: "events"},
		{OID: 11, NamespaceOID: 20, Schema: "public", Name: "owners"},
		{OID: 12, NamespaceOID: 20, Schema: "public", Name: "teams"},
	}
	bound, err := parser.Bind(statement, identities, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{
		Statement: statement, Bound: bound, Language: "en", BuiltinOperatorsVisible: true,
		Relations: []*pgdb.Relation{
			{OID: 10, NamespaceOID: 20, Schema: "public", Name: "events", Columns: []pgdb.Column{
				{AttributeNumber: 1, Name: "id", TypeOID: 23},
				{AttributeNumber: 2, Name: "owner_id", TypeOID: 23},
				{AttributeNumber: 3, Name: "optional", TypeOID: 23, Nullable: true},
				{AttributeNumber: 4, Name: "amount", TypeOID: 23, Nullable: true},
				{AttributeNumber: 5, Name: "created_at", TypeOID: 1184, Nullable: true},
				{AttributeNumber: 6, Name: "label", TypeOID: 25, Nullable: true},
			}},
			{OID: 11, NamespaceOID: 20, Schema: "public", Name: "owners", Columns: []pgdb.Column{
				{AttributeNumber: 1, Name: "id", TypeOID: 25},
				{AttributeNumber: 2, Name: "optional", TypeOID: 23, Nullable: true},
				{AttributeNumber: 3, Name: "amount", TypeOID: 1700},
				{AttributeNumber: 4, Name: "created_at", TypeOID: 1082},
			}},
			{OID: 12, NamespaceOID: 20, Schema: "public", Name: "teams", Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 23}}},
		},
	}
}

func queryExpressionRule(t *testing.T, name string) Rule {
	t.Helper()
	for _, rule := range QueryExpressionRules() {
		if rule.Name() == name {
			return rule
		}
	}
	t.Fatalf("missing rule %s", name)
	return nil
}

func TestQueryExpressionASTRulesStableFieldsAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql, rule, clause string
		want                    int
	}{
		{"mixed boundary", `SELECT e.id FROM events e, owners o JOIN teams t ON t.id=o.id`, "PG.MIXED_JOIN_SYNTAX", "FROM", 1},
		{"explicit only", `SELECT e.id FROM events e JOIN owners o ON e.owner_id=o.optional`, "PG.MIXED_JOIN_SYNTAX", "", 0},
		{"comma only", `SELECT e.id FROM events e, owners o WHERE e.owner_id=o.optional`, "PG.MIXED_JOIN_SYNTAX", "", 0},
		{"duplicate alias", `SELECT e.id AS value, e.owner_id AS value FROM events e`, "PG.DUPLICATE_OUTPUT_ALIAS", "SELECT", 1},
		{"distinct aliases", `SELECT e.id AS value, e.owner_id AS owner FROM events e`, "PG.DUPLICATE_OUTPUT_ALIAS", "", 0},
		{"nested aliases isolated", `SELECT e.id AS value, (SELECT o.id AS value FROM owners o) FROM events e`, "PG.DUPLICATE_OUTPUT_ALIAS", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			rule := queryExpressionRule(t, tc.rule)
			if rule.Requirements() != RequiresAST {
				t.Fatalf("requirement=%s", rule.Requirements())
			}
			issues := NewRegistry(rule).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryExpressionFacts)
			}
			for _, issue := range issues {
				if issue.Rule != tc.rule || issue.Source != analysis.IssueSourceAST || issue.Category != "MAINTAINABILITY" || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Severity != analysis.SeverityNotice || issue.Clause != tc.clause || issue.Schema != "" || issue.Table != "" || issue.Column != "" || issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset || issue.Description.Text == "" {
					t.Fatalf("stable fields=%#v", issue)
				}
				assertQueryExpressionReviewSuggestion(t, rule, issue)
			}
		})
	}
}

func TestORToScalarArrayCandidateRequiresBuiltinScopedColumn(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		mutate    func(*AnalyzeContext)
		wantTable string
	}{
		{"two-value boundary", `SELECT e.id FROM events e WHERE e.id=1 OR 2=e.id`, nil, "events"},
		{"typed numeric values", `SELECT e.id FROM events e WHERE e.id=1::int4 OR e.id=2::bigint`, nil, "events"},
		{"alias shadowing nested block", `SELECT e.id FROM events e WHERE EXISTS (SELECT 1 FROM owners e WHERE e.id='a' OR e.id='b')`, nil, "owners"},
		{"update target scope", `UPDATE events e SET amount=1 WHERE e.id=1 OR e.id=2`, nil, "events"},
		{"different columns", `SELECT e.id FROM events e WHERE e.id=1 OR e.owner_id=2`, nil, ""},
		{"expression branch", `SELECT e.id FROM events e WHERE e.id=1 OR e.id=abs(2)`, nil, ""},
		{"schema-qualified builtin operator", `SELECT e.id FROM events e WHERE e.id OPERATOR(pg_catalog.=) 1 OR e.id OPERATOR(pg_catalog.=) 2`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, "events"},
		{"unproven unqualified operator", `SELECT e.id FROM events e WHERE e.id=1 OR e.id=2`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, ""},
		{"ambiguous unqualified", `SELECT e.id FROM events e JOIN teams t ON e.id=t.id WHERE id=1 OR id=2`, nil, ""},
		{"missing catalog", `SELECT e.id FROM events e WHERE e.id=1 OR e.id=2`, func(c *AnalyzeContext) { c.Relations = nil }, ""},
		{"domain or extension type", `SELECT e.id FROM events e WHERE e.id=1 OR e.id=2`, func(c *AnalyzeContext) { c.Relations[0].Columns[0].TypeOID = 90000 }, ""},
		{"incompatible casts", `SELECT e.id FROM events e WHERE e.id='a'::text OR e.id='b'::text`, nil, ""},
		{"numeric cast is not exact integer equality", `SELECT e.id FROM events e WHERE e.id=1.5::numeric OR e.id=2.5::numeric`, nil, ""},
		{"positional column aliases", `SELECT e.id FROM events e(owner_id, id) WHERE e.id=1 OR e.id=2`, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			if tc.mutate != nil {
				tc.mutate(ctx)
			}
			rule := queryExpressionRule(t, "PG.OR_TO_SCALAR_ARRAY_CANDIDATE")
			issues := NewRegistry(rule).Analyze(ctx)
			if (len(issues) == 1) != (tc.wantTable != "") {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryExpressionFacts)
			}
			if len(issues) == 1 {
				assertCatalogQueryExpressionIssue(t, rule, issues[0], tc.wantTable, "id", "WHERE")
			}
		})
	}
}

func TestDateLiteralImplicitCastUsesTemporalCatalogType(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		mutate    func(*AnalyzeContext)
		want      bool
	}{
		{"timestamptz unknown literal", `SELECT e.id FROM events e WHERE e.created_at >= '01/02/2024'`, nil, true},
		{"date nested scope", `SELECT e.id FROM events e WHERE EXISTS (SELECT 1 FROM owners o WHERE o.created_at='2024-01-02')`, nil, true},
		{"delete target scope", `DELETE FROM events e WHERE e.created_at<'2024-01-02'`, nil, true},
		{"typed date", `SELECT e.id FROM events e WHERE e.created_at >= TIMESTAMPTZ '2024-01-02 00:00Z'`, nil, false},
		{"text column", `SELECT e.id FROM events e WHERE e.label='2024-01-02'`, nil, false},
		{"unknown type", `SELECT e.id FROM events e WHERE e.created_at='2024-01-02'`, func(c *AnalyzeContext) { c.Relations[0].Columns[4].TypeOID = 0 }, false},
		{"unproven unqualified operator", `SELECT e.id FROM events e WHERE e.created_at='2024-01-02'`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, false},
		{"explicit builtin operator", `SELECT e.id FROM events e WHERE e.created_at OPERATOR(pg_catalog.=) '2024-01-02'`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, true},
		{"missing binding", `SELECT e.id FROM events e WHERE e.created_at='2024-01-02'`, func(c *AnalyzeContext) { c.Bound = nil }, false},
		{"positional column aliases", `SELECT e.id FROM events e(id, owner_id, optional, amount, label, created_at) WHERE e.created_at='2024-01-02'`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			if tc.mutate != nil {
				tc.mutate(ctx)
			}
			rule := queryExpressionRule(t, "PG.DATE_LITERAL_IMPLICIT_CAST")
			issues := NewRegistry(rule).Analyze(ctx)
			if (len(issues) == 1) != tc.want {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryExpressionFacts)
			}
			if len(issues) == 1 {
				table := "events"
				if strings.Contains(tc.name, "nested") {
					table = "owners"
				}
				assertCatalogQueryExpressionIssue(t, rule, issues[0], table, "created_at", "WHERE")
			}
		})
	}
}

func TestAggregateSemanticRulesRequireExplicitBuiltinAndCatalogProof(t *testing.T) {
	for _, tc := range []struct {
		name, sql, rule, column string
		mutate                  func(*AnalyzeContext)
		want                    bool
	}{
		{"nullable count", `SELECT pg_catalog.count(e.optional) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, true},
		{"nullable distinct count", `SELECT pg_catalog.count(DISTINCT e.optional) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, true},
		{"not-null count", `SELECT pg_catalog.count(e.id) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, false},
		{"outer join null extension", `SELECT pg_catalog.count(o.id) FROM events e LEFT JOIN owners o ON e.owner_id::text=o.id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, true},
		{"right join null extension", `SELECT pg_catalog.count(e.id) FROM events e RIGHT JOIN owners o ON e.owner_id::text=o.id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, true},
		{"full join null extension", `SELECT pg_catalog.count(o.id) FROM events e FULL JOIN owners o ON e.owner_id::text=o.id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, true},
		{"nullable side rejected before count", `SELECT pg_catalog.count(o.id) FROM events e LEFT JOIN owners o ON e.owner_id::text=o.id WHERE o.id IS NOT NULL`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, false},
		{"preserved side predicate leaves extension", `SELECT pg_catalog.count(o.id) FROM events e LEFT JOIN owners o ON e.owner_id::text=o.id WHERE e.id IS NOT NULL`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, true},
		{"preserved outer side", `SELECT pg_catalog.count(e.id) FROM events e LEFT JOIN owners o ON e.owner_id::text=o.id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, false},
		{"nested alias shadow", `SELECT (SELECT pg_catalog.count(e.optional) FROM owners e) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, true},
		{"derived alias shadows outer relation", `SELECT (SELECT pg_catalog.count(e.optional) FROM (SELECT NULL::int4 AS optional) e) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, false},
		{"merged USING namespace", `SELECT pg_catalog.count(optional) FROM events e FULL JOIN owners o USING(optional)`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, false},
		{"correlated outer join aggregate", `SELECT e.owner_id, (SELECT pg_catalog.count(o.id)) FROM events e LEFT JOIN owners o ON o.id=e.owner_id::text GROUP BY e.owner_id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, true},
		{"correlated outer grouped sum", `SELECT e.owner_id, (SELECT pg_catalog.sum(e.id)) FROM events e GROUP BY e.owner_id`, "PG.NULLABLE_SUM_RESULT", "id", nil, false},
		{"correlated outer global sum", `SELECT (SELECT pg_catalog.sum(e.id)) FROM events e`, "PG.NULLABLE_SUM_RESULT", "id", nil, true},
		{"ambiguous unqualified count", `SELECT pg_catalog.count(id) FROM events e JOIN teams t ON e.id=t.id`, "PG.COUNT_NULLABLE_COLUMN", "id", nil, false},
		{"unqualified count unresolved", `SELECT count(e.optional) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, false},
		{"user count", `SELECT app.count(e.optional) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, false},
		{"numeric sum", `SELECT pg_catalog.sum(e.amount) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", nil, true},
		{"numeric distinct sum", `SELECT pg_catalog.sum(DISTINCT e.amount) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", nil, true},
		{"sum nonnullable still nullable on empty input", `SELECT pg_catalog.sum(e.id) FROM events e`, "PG.NULLABLE_SUM_RESULT", "id", nil, true},
		{"ordinary group nonnullable", `SELECT e.owner_id, pg_catalog.sum(e.id) FROM events e GROUP BY e.owner_id`, "PG.NULLABLE_SUM_RESULT", "id", nil, false},
		{"nonempty grouping set nonnullable", `SELECT e.owner_id, pg_catalog.sum(e.id) FROM events e GROUP BY GROUPING SETS ((e.owner_id))`, "PG.NULLABLE_SUM_RESULT", "id", nil, false},
		{"rollup empty group", `SELECT e.owner_id, pg_catalog.sum(e.id) FROM events e GROUP BY ROLLUP(e.owner_id)`, "PG.NULLABLE_SUM_RESULT", "id", nil, true},
		{"group aggregate filter may be empty", `SELECT e.owner_id, pg_catalog.sum(e.id) FILTER (WHERE e.id>0) FROM events e GROUP BY e.owner_id`, "PG.NULLABLE_SUM_RESULT", "id", nil, true},
		{"group nullable may be all null", `SELECT e.owner_id, pg_catalog.sum(e.amount) FROM events e GROUP BY e.owner_id`, "PG.NULLABLE_SUM_RESULT", "amount", nil, true},
		{"group outer null extension", `SELECT e.id, pg_catalog.sum(o.amount) FROM events e LEFT JOIN owners o ON e.owner_id::text=o.id GROUP BY e.id`, "PG.NULLABLE_SUM_RESULT", "amount", nil, true},
		{"coalesced sum handled", `SELECT coalesce(pg_catalog.sum(e.amount), 0) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", nil, false},
		{"nullable coalesce fallback", `SELECT coalesce(pg_catalog.sum(e.amount), NULL::numeric) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", nil, true},
		{"unqualified sum unresolved", `SELECT sum(e.amount) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", nil, false},
		{"unsupported sum overload", `SELECT pg_catalog.sum(e.amount) FROM events e`, "PG.NULLABLE_SUM_RESULT", "amount", func(c *AnalyzeContext) { c.Relations[0].Columns[3].TypeOID = 2950 }, false},
		{"missing column catalog", `SELECT pg_catalog.count(e.optional) FROM events e`, "PG.COUNT_NULLABLE_COLUMN", "optional", func(c *AnalyzeContext) { c.Relations[0].Columns = nil }, false},
		{"positional column aliases", `SELECT pg_catalog.count(e.optional) FROM events e(id, owner_id, amount, optional)`, "PG.COUNT_NULLABLE_COLUMN", "optional", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			if tc.mutate != nil {
				tc.mutate(ctx)
			}
			rule := queryExpressionRule(t, tc.rule)
			issues := NewRegistry(rule).Analyze(ctx)
			if (len(issues) == 1) != tc.want {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryExpressionFacts)
			}
			if len(issues) == 1 {
				table := "events"
				if strings.Contains(tc.name, "outer join null") || strings.Contains(tc.name, "full join null") || strings.Contains(tc.name, "leaves extension") || strings.Contains(tc.name, "group outer") || strings.Contains(tc.name, "nested alias") || strings.Contains(tc.name, "correlated outer join") {
					table = "owners"
				}
				assertCatalogQueryExpressionIssue(t, rule, issues[0], table, tc.column, "SELECT")
			}
		})
	}
}

func TestQueryExpressionRulesAreDeterministicAndLocalized(t *testing.T) {
	ctx := queryExpressionTestContext(t, `SELECT e.id AS value, e.owner_id AS value FROM events e, owners o JOIN teams t ON t.id=o.optional WHERE e.id=1 OR e.id=2`)
	rules := QueryExpressionRules()
	first := NewRegistry(rules...).Analyze(ctx)
	second := NewRegistry(rules...).Analyze(ctx)
	if !reflect.DeepEqual(first, second) || len(first) != 3 {
		t.Fatalf("unstable issues: first=%#v second=%#v", first, second)
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ctx.Catalog, ctx.Language = catalog, "zh-CN"
	chinese := NewRegistry(rules...).Analyze(ctx)
	if len(chinese) != len(first) {
		t.Fatalf("localized issue count=%d want=%d", len(chinese), len(first))
	}
	for index := range first {
		if first[index].Description.Text == chinese[index].Description.Text || chinese[index].Description.Text == "" || first[index].Suggestions[0].Reason == chinese[index].Suggestions[0].Reason {
			t.Fatalf("translation not selected: English=%#v Chinese=%#v", first[index], chinese[index])
		}
	}
}

func assertCatalogQueryExpressionIssue(t *testing.T, rule Rule, issue *analysis.Issue, table, column, clause string) {
	t.Helper()
	severity := analysis.SeverityInfo
	if rule.Name() == "PG.DATE_LITERAL_IMPLICIT_CAST" {
		severity = analysis.SeverityWarning
	}
	if issue.Rule != rule.Name() || issue.Source != analysis.IssueSourceCombined || issue.Category == "" || issue.Type != strings.TrimPrefix(rule.Name(), "PG.") || issue.Severity != severity || issue.Clause != clause || issue.Schema != "public" || issue.Table != table || issue.Column != column || issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset || issue.Description.Text == "" {
		t.Fatalf("stable fields=%#v", issue)
	}
	assertQueryExpressionReviewSuggestion(t, rule, issue)
}

func assertQueryExpressionReviewSuggestion(t *testing.T, rule Rule, issue *analysis.Issue) {
	t.Helper()
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].ID != rule.SubRules()[0] || issue.Suggestions[0].Type != analysis.SuggestionRewrite || issue.Suggestions[0].Summary == "" || issue.Suggestions[0].Reason == "" || issue.Suggestions[0].Action != nil {
		t.Fatalf("unsafe or incomplete suggestion=%#v", issue.Suggestions)
	}
}

func TestQueryExpressionRuleMessagesHaveChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"Column": "amount", "Alias": "value", "Type": "timestamptz"}
	for _, rule := range QueryExpressionRules() {
		for _, message := range queryExpressionMessages[strings.TrimPrefix(rule.Name(), "PG.")] {
			t.Run(message.ID, func(t *testing.T) {
				english := localize(catalog, "", message, data)
				chinese := localize(catalog, "zh-CN", message, data)
				if english == "" || chinese == "" || english == chinese {
					t.Fatalf("English=%q Chinese=%q", english, chinese)
				}
			})
		}
	}
}
