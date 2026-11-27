package optimizer

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func queryGroupingContext(t testing.TB, sql string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{
		OID: 10, Schema: "public", Name: "events",
		Columns: []pgdb.Column{
			{AttributeNumber: 1, Name: "id", TypeOID: 23, TypeName: "int4"},
			{AttributeNumber: 2, Name: "tenant_id", TypeOID: 23, TypeName: "int4"},
			{AttributeNumber: 3, Name: "big_tenant_id", TypeOID: 20, TypeName: "int8"},
			{AttributeNumber: 4, Name: "status", TypeOID: 25, TypeName: "text", CollationOID: 100},
			{AttributeNumber: 5, Name: "varchar_status", TypeOID: 1043, TypeName: "varchar", CollationOID: 100},
			{AttributeNumber: 6, Name: "status_alt", TypeOID: 25, TypeName: "text", CollationOID: 101},
			{AttributeNumber: 7, Name: "created_at", TypeOID: 1114, TypeName: "timestamp"},
			{AttributeNumber: 8, Name: "event_date", TypeOID: 1082, TypeName: "date"},
			{AttributeNumber: 9, Name: "extension_value", TypeOID: 90000, TypeName: "extension_value"},
		},
	}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Language: "en", BuiltinOperatorsVisible: true}
}

func queryGroupingIssues(ctx *AnalyzeContext) []*analysis.Issue {
	return NewRegistry(QueryGroupingRules()...).Analyze(ctx)
}

func TestQueryGroupingRulesCatalogProvenCandidates(t *testing.T) {
	ctx := queryGroupingContext(t, `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status HAVING status = 'open'`)
	issues := queryGroupingIssues(ctx)
	if len(issues) != 2 {
		t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryGroupingFacts)
	}
	for _, issue := range issues {
		if issue.Source != analysis.IssueSourceCombined || issue.Category != "PERFORMANCE" || issue.Severity != analysis.SeverityInfo ||
			issue.Schema != "public" || issue.Table != "events" || issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset ||
			issue.Description.Text == "" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil ||
			issue.Suggestions[0].Type != analysis.SuggestionRewrite || issue.Suggestions[0].Summary == "" || issue.Suggestions[0].Reason == "" {
			t.Fatalf("unstable fields=%#v", issue)
		}
		switch issue.Rule {
		case "PG.REDUNDANT_GROUP_BY_EQUALITY":
			if issue.Type != "REDUNDANT_GROUP_BY_EQUALITY" || issue.Clause != "GROUP_BY" || issue.Column != "tenant_id" || issue.Suggestions[0].ID != "PG.REDUNDANT_GROUP_BY_EQUALITY.REVIEW_KEY" {
				t.Fatalf("redundant issue=%#v", issue)
			}
		case "PG.HAVING_ROW_FILTER_CANDIDATE":
			if issue.Type != "HAVING_ROW_FILTER_CANDIDATE" || issue.Clause != "HAVING" || issue.Column != "status" || issue.Suggestions[0].ID != "PG.HAVING_ROW_FILTER_CANDIDATE.REVIEW_PUSHDOWN" {
				t.Fatalf("having issue=%#v", issue)
			}
		default:
			t.Fatalf("unexpected rule=%s", issue.Rule)
		}
	}
}

func TestQueryGroupingHavingColumnComparisonRequiresBothGroupedBuiltins(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      bool
	}{
		{"same builtin family", `SELECT tenant_id, id, count(*) FROM events GROUP BY tenant_id, id HAVING tenant_id = id`, true},
		{"cross integer signature", `SELECT tenant_id, big_tenant_id, count(*) FROM events GROUP BY tenant_id, big_tenant_id HAVING tenant_id = big_tenant_id`, true},
		{"range comparison", `SELECT tenant_id, id, count(*) FROM events GROUP BY tenant_id, id HAVING tenant_id < id`, true},
		{"peer not grouped", `SELECT tenant_id, count(*) FROM events GROUP BY tenant_id HAVING tenant_id = id`, false},
		{"different builtin families", `SELECT tenant_id, status, count(*) FROM events GROUP BY tenant_id, status HAVING tenant_id = status`, false},
		{"same family without exact signature", `SELECT created_at, event_date, count(*) FROM events GROUP BY created_at, event_date HAVING created_at = event_date`, false},
		{"collation mismatch", `SELECT status, status_alt, count(*) FROM events GROUP BY status, status_alt HAVING status = status_alt`, false},
		{"extension type", `SELECT extension_value, id, count(*) FROM events GROUP BY extension_value, id HAVING extension_value = extension_value`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := queryGroupingIssues(queryGroupingContext(t, tc.sql))
			if (len(issues) == 1) != tc.want {
				t.Fatalf("issues=%#v", issues)
			}
			if tc.want && issues[0].Rule != "PG.HAVING_ROW_FILTER_CANDIDATE" {
				t.Fatalf("issue=%#v", issues[0])
			}
		})
	}
}

func TestQueryGroupingRulesRequireExactCatalogEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
		edit func(*AnalyzeContext)
		want int
	}{
		{"baseline", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(*AnalyzeContext) {}, 1},
		{"reversed equality", `SELECT tenant_id, status, count(*) FROM events WHERE 7 = tenant_id GROUP BY tenant_id, status`, func(*AnalyzeContext) {}, 1},
		{"typed compatible equality", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7::bigint GROUP BY tenant_id, status`, func(*AnalyzeContext) {}, 1},
		{"bare operator visibility absent", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, 0},
		{"qualified builtin without path proof", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id OPERATOR(pg_catalog.=) 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, 1},
		{"qualified builtin and qualified cast", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id OPERATOR(pg_catalog.=) 7::bigint GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, 1},
		{"qualified builtin but unproven cast name", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id OPERATOR(pg_catalog.=) 7::int8 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, 0},
		{"qualified builtin having without path proof", `SELECT status, count(*) FROM events GROUP BY status HAVING status OPERATOR(pg_catalog.=) 'open'`, func(c *AnalyzeContext) { c.BuiltinOperatorsVisible = false }, 1},
		{"qualified custom rejected", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id OPERATOR(custom.=) 7 GROUP BY tenant_id, status`, func(*AnalyzeContext) {}, 0},
		{"qualified custom having rejected", `SELECT status, count(*) FROM events GROUP BY status HAVING status OPERATOR(custom.=) 'open'`, func(*AnalyzeContext) {}, 0},
		{"positional relation column aliases", `SELECT e.tenant_id, e.status, count(*) FROM events AS e(tenant_id, id, status) WHERE e.tenant_id = 7 GROUP BY e.tenant_id, e.status`, func(*AnalyzeContext) {}, 0},
		{"no bound statement", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.Bound = nil }, 0},
		{"no catalog snapshot", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.Relations = nil }, 0},
		{"wrong binding oid", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.Bound.Relations[0].OID = 99 }, 0},
		{"unknown catalog type", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`, func(c *AnalyzeContext) { c.Relations[0].Columns[1].TypeOID = 0 }, 0},
		{"varchar requires coercion rather than exact signature", `SELECT varchar_status, status, count(*) FROM events WHERE varchar_status = 'open' GROUP BY varchar_status, status`, func(*AnalyzeContext) {}, 0},
		{"extension catalog type", `SELECT extension_value, status, count(*) FROM events WHERE extension_value = 'x' GROUP BY extension_value, status`, func(*AnalyzeContext) {}, 0},
		{"explicit mismatched type", `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = '7'::text GROUP BY tenant_id, status`, func(*AnalyzeContext) {}, 0},
		{"having explicit mismatch", `SELECT tenant_id, count(*) FROM events GROUP BY tenant_id HAVING tenant_id = '7'::text`, func(*AnalyzeContext) {}, 0},
		{"nested block unsupported", `SELECT * FROM (SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status) q`, func(*AnalyzeContext) {}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryGroupingContext(t, tc.sql)
			tc.edit(ctx)
			if issues := queryGroupingIssues(ctx); len(issues) != tc.want {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryGroupingFacts)
			}
		})
	}
}

func TestQueryGroupingRulesResolveAliasesWithoutSelfJoinLeakage(t *testing.T) {
	ctx := queryGroupingContext(t, `SELECT e.tenant_id, e.status, count(*) FROM events e JOIN events x ON x.id = e.id WHERE e.tenant_id = 7 GROUP BY e.tenant_id, e.status`)
	ctx.Bound, _ = parser.Bind(ctx.Statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if issues := queryGroupingIssues(ctx); len(issues) != 1 || issues[0].Column != "tenant_id" {
		t.Fatalf("qualified issues=%#v", issues)
	}

	ambiguous := queryGroupingContext(t, `SELECT e.tenant_id, e.status, count(*) FROM events e JOIN events x ON x.id = e.id WHERE tenant_id = 7 GROUP BY e.tenant_id, e.status`)
	ambiguous.Bound, _ = parser.Bind(ambiguous.Statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if issues := queryGroupingIssues(ambiguous); len(issues) != 0 {
		t.Fatalf("ambiguous issues=%#v", issues)
	}
}

func TestQueryGroupingRulesDeduplicateAndExportStableOrder(t *testing.T) {
	rules := QueryGroupingRules()
	if len(rules) != 2 || rules[0].Name() != "PG.REDUNDANT_GROUP_BY_EQUALITY" || rules[1].Name() != "PG.HAVING_ROW_FILTER_CANDIDATE" {
		t.Fatalf("rules=%#v", rules)
	}
	for _, rule := range rules {
		if rule.Requirements() != RequiresMetadata || len(rule.SubRules()) != 0 {
			t.Fatalf("rule contract: %s %s %#v", rule.Name(), rule.Requirements(), rule.SubRules())
		}
	}
	ctx := queryGroupingContext(t, `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 AND tenant_id = 7 GROUP BY tenant_id, status`)
	if issues := queryGroupingIssues(ctx); len(issues) != 1 {
		t.Fatalf("dedup issues=%#v", issues)
	}
}

func TestQueryGroupingRulesLanguagesAndRequestOverride(t *testing.T) {
	ctx := queryGroupingContext(t, `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status HAVING status = 'open'`)
	englishCatalog := sqli18n.NewCatalog()
	ctx.Catalog = englishCatalog
	english := queryGroupingIssues(ctx)

	translations := []byte(`[PGRedundantGroupByEqualityDescription]
other = "ZH GROUP {{.Column}}"
[PGRedundantGroupByEqualitySummary]
other = "ZH GROUP SUMMARY"
[PGRedundantGroupByEqualityReason]
other = "ZH GROUP REASON"
[PGHavingRowFilterCandidateDescription]
other = "ZH HAVING {{.Column}}"
[PGHavingRowFilterCandidateSummary]
other = "ZH HAVING SUMMARY"
[PGHavingRowFilterCandidateReason]
other = "ZH HAVING REASON"
`)
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFileFS(fstest.MapFS{"zh.toml": &fstest.MapFile{Data: translations}}, "zh.toml"); err != nil {
		t.Fatal(err)
	}
	ctx.Catalog, ctx.Language = catalog, "zh-CN"
	chinese := queryGroupingIssues(ctx)
	ctx.Language = "en"
	override := queryGroupingIssues(ctx)
	if len(english) != 2 || len(chinese) != 2 || len(override) != 2 {
		t.Fatalf("counts=%d/%d/%d", len(english), len(chinese), len(override))
	}
	for i := range english {
		if english[i].Description.Text == chinese[i].Description.Text || !strings.HasPrefix(chinese[i].Description.Text, "ZH ") || override[i].Description.Text != english[i].Description.Text {
			t.Fatalf("language issue %d: %q / %q / %q", i, english[i].Description.Text, chinese[i].Description.Text, override[i].Description.Text)
		}
	}
}
